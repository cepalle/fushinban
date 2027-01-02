// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"
	"uuid"

	"golang.org/x/sync/errgroup"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/fsm"
	"github.com/cepalle/fushinban/internal/macro"
	"github.com/cepalle/fushinban/internal/store"
)

const testNotificationTimeout = 10 * time.Second

func (s *Server) handleSimulateNotification(w http.ResponseWriter, r *http.Request) {
	var req NotificationSimulateRequest
	if err := decodeJSONWithWriter(w, r, &req); err != nil {
		writeDecodeError(w, r, err)
		return
	}
	hostName, serviceDesc, objType, notifType, errMsg := validateNotificationSimulateRequest(req)
	if errMsg != "" {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", errMsg)
		return
	}

	// Enforce contact scope strictly BEFORE disclosing whether the object exists.
	scope := scopeOf(r)
	if objType == domain.ObjectService {
		if !scope.AllowsService(hostName, serviceDesc) {
			writeProblemReq(w, r, http.StatusForbidden, "forbidden", "target service is outside your contact scope")
			return
		}
	} else if !scope.AllowsHost(hostName) {
		writeProblemReq(w, r, http.StatusForbidden, "forbidden", "target host is outside your contact scope")
		return
	}

	if s.config == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "broker_unavailable", "broker is not configured")
		return
	}
	snap, err := s.getConfigSnapshot(r.Context())
	if err != nil {
		s.writeBadGatewayError(w, r, "load compiled config for notification simulation failed", err)
		return
	}
	objs, err := snap.parsedObjects()
	if err != nil || objs == nil {
		s.writeInternalError(w, r, "parse compiled config for notification simulation failed", err)
		return
	}

	hostCfg := objs.hostsByName[hostName]
	var svcCfg *domain.Service
	if objType == domain.ObjectService {
		svcCfg = objs.servicesByKey[domain.ServiceKey{HostName: hostName, Description: serviceDesc}]
		if svcCfg == nil {
			writeProblemReq(w, r, http.StatusNotFound, "not_found", "service not found")
			return
		}
	} else if hostCfg == nil {
		writeProblemReq(w, r, http.StatusNotFound, "not_found", "host not found")
		return
	}

	now := s.nowTime().UTC()
	customTS := false
	if req.Timestamp != nil && !req.Timestamp.IsZero() {
		now = req.Timestamp.UTC()
		customTS = true
	}

	ctx := r.Context()
	rt := s.loadSimulationRuntimeState(ctx, objType, hostName, serviceDesc, svcCfg, objs)

	var (
		hostEscs []domain.HostEscalation
		svcEscs  []domain.ServiceEscalation
		svcPrnts map[domain.ServiceKey][]domain.ServiceKey
	)
	if objType == domain.ObjectHost {
		hostEscs = objs.hostEscsByHost[hostName]
	} else {
		svcKey := domain.ServiceKey{HostName: hostName, Description: serviceDesc}
		svcEscs = objs.svcEscsByKey[svcKey]
		if svcCfg != nil && len(svcCfg.Parents) > 0 {
			svcPrnts = map[domain.ServiceKey][]domain.ServiceKey{
				svcKey: svcCfg.Parents,
			}
		}
	}

	evalCtx := fsm.EvalContext{
		Now:                   now,
		Periods:               objs.tpEval,
		SuppressImpactAlerts:  true,
		ContactGroups:         objs.cgsByName,
		HostDependencies:      objs.HostDeps,
		ServiceDependencies:   objs.ServiceDeps,
		HostStates:            rt.hostStates,
		ServiceStates:         rt.svcStates,
		EnableNotifications:   objs.Settings.EnableNotifications,
		SoftStateDependencies: objs.Settings.SoftStateDependencies,
		ServiceParents:        svcPrnts,
	}

	var (
		problemDur    time.Duration
		hasProblemDur bool
	)
	if req.ProblemDurationSec != nil {
		problemDur = time.Duration(*req.ProblemDurationSec) * time.Second
		hasProblemDur = true
	}

	res := fsm.SimulateNotification(fsm.NotificationSimulationInput{
		ObjectType:         objType,
		Host:               hostCfg,
		HostStatus:         rt.hostStatus,
		Service:            svcCfg,
		ServiceStatus:      rt.svcStatus,
		State:              req.State,
		NotificationType:   notifType,
		NotificationNumber: req.NotificationNumber,
		ProblemDuration:    problemDur,
		HasProblemDuration: hasProblemDur,
		Timestamp:          now,
		CustomTimestamp:    customTS,
		Contacts:           objs.contactsByName,
		ContactGroups:      objs.cgsByName,
		NotificationWays:   objs.waysByName,
		HostEscalations:    hostEscs,
		SvcEscalations:     svcEscs,
		Downtimes:          rt.downtimes,
		HasDowntimes:       rt.hasDowntimes,
		ContactDowntimes:   rt.contactDTs,
		EvalCtx:            evalCtx,
	})
	res = redactSimulationResultForRole(res, currentRole(r))
	writeJSON(w, http.StatusOK, res)
}

type simRuntimeState struct {
	hostStatus   *domain.HostStatus
	svcStatus    *domain.ServiceStatus
	hostStates   map[string]*domain.HostStatus
	svcStates    map[domain.ServiceKey]*domain.ServiceStatus
	downtimes    []domain.Downtime
	hasDowntimes bool
	contactDTs   []domain.ContactDowntime
}

func (s *Server) loadSimulationRuntimeState(
	ctx context.Context,
	objType domain.ObjectType,
	hostName, serviceDesc string,
	svcCfg *domain.Service,
	objs *parsedConfigObjects,
) simRuntimeState {
	out := simRuntimeState{
		hostStates: make(map[string]*domain.HostStatus),
		svcStates:  make(map[domain.ServiceKey]*domain.ServiceStatus),
	}

	var (
		targetHost *domain.HostStatus
		targetSvc  *domain.ServiceStatus
		depHosts   []domain.HostStatus
		depSvcs    []domain.ServiceStatus
		objDTs     []domain.Downtime
		hasObjDTs  bool
		contactDTs []domain.ContactDowntime
	)

	var svcParents []domain.ServiceKey
	if svcCfg != nil {
		svcParents = svcCfg.Parents
	}
	masterHosts, masterSvcs := collectDependencyMasterKeys(objType, hostName, serviceDesc, objs.HostDeps, objs.ServiceDeps, svcParents)

	g, gCtx := errgroup.WithContext(ctx)

	if s.stateStore != nil {
		g.Go(func() error {
			if h, err := s.stateStore.GetHost(gCtx, hostName); err == nil && h != nil {
				targetHost = h
			} else if err != nil && !errors.Is(err, store.ErrNotFound) {
				s.logger.Debug("notification simulate GetHost failed; continuing with config defaults", "host", hostName, "err", err)
			}
			return nil
		})
		if objType == domain.ObjectService {
			g.Go(func() error {
				if svc, err := s.stateStore.GetService(gCtx, hostName, serviceDesc); err == nil && svc != nil {
					targetSvc = svc
				} else if err != nil && !errors.Is(err, store.ErrNotFound) {
					s.logger.Debug("notification simulate GetService failed; continuing with config defaults", "host", hostName, "service", serviceDesc, "err", err)
				}
				return nil
			})
		}
		if len(masterHosts) > 0 {
			g.Go(func() error {
				if s.store != nil {
					if fetched, err := s.store.GetHostsByNames(gCtx, masterHosts, true); err == nil {
						depHosts = fetched
					}
					return nil
				}
				local := make([]domain.HostStatus, 0, len(masterHosts))
				for _, mh := range masterHosts {
					if h, err := s.stateStore.GetHost(gCtx, mh); err == nil && h != nil {
						local = append(local, *h)
					}
				}
				depHosts = local
				return nil
			})
		}
		if len(masterSvcs) > 0 {
			g.Go(func() error {
				if s.store != nil {
					if fetched, err := s.store.GetServicesByKeys(gCtx, masterSvcs, true); err == nil {
						depSvcs = fetched
					}
					return nil
				}
				local := make([]domain.ServiceStatus, 0, len(masterSvcs))
				for _, mk := range masterSvcs {
					if svc, err := s.stateStore.GetService(gCtx, mk.HostName, mk.Description); err == nil && svc != nil {
						local = append(local, *svc)
					}
				}
				depSvcs = local
				return nil
			})
		}
	}

	if s.opStore != nil {
		g.Go(func() error {
			// Load all non-cancelled host and service downtimes for hostName (activeOnly=false)
			// so future or past simulated At Time timestamps accurately match scheduled windows.
			if dts, err := s.opStore.ListDowntimes(gCtx, hostName, "", false); err == nil {
				objDTs = dts
				hasObjDTs = true
			} else {
				s.logger.Debug("notification simulate ListDowntimes failed; falling back to live status flag", "host", hostName, "err", err)
			}
			return nil
		})
	}

	if s.contactDTStore != nil {
		g.Go(func() error {
			// Load non-cancelled contact downtimes across all windows (activeOnly=false) so
			// simulations targeting past or future timestamps match scheduled contact downtimes.
			if dts, err := s.contactDTStore.ListContactDowntimes(gCtx, "", false); err == nil {
				contactDTs = dts
			}
			return nil
		})
	}

	if err := g.Wait(); err != nil {
		s.logger.Debug("notification simulate runtime state wait failed", "host", hostName, "err", err)
	}

	for i := range depHosts {
		h := depHosts[i]
		out.hostStates[h.Name] = &h
	}
	if targetHost != nil {
		out.hostStatus = targetHost
		out.hostStates[targetHost.Name] = targetHost
	}
	for i := range depSvcs {
		svc := depSvcs[i]
		out.svcStates[svc.Key()] = &svc
	}
	if targetSvc != nil {
		out.svcStatus = targetSvc
		out.svcStates[targetSvc.Key()] = targetSvc
	}
	out.downtimes = objDTs
	out.hasDowntimes = hasObjDTs
	out.contactDTs = contactDTs
	return out
}

func (s *Server) handleTestNotification(w http.ResponseWriter, r *http.Request) {
	var req NotificationTestRequest
	if err := decodeJSONWithWriter(w, r, &req); err != nil {
		writeDecodeError(w, r, err)
		return
	}
	contactName := strings.TrimSpace(req.ContactName)
	if contactName == "" {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", "contact_name is required")
		return
	}
	if s.config == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "broker_unavailable", "broker is not configured")
		return
	}
	if s.testNotifier == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "notifier_unavailable", "notification diagnostic engine is not initialized")
		return
	}

	snap, err := s.getConfigSnapshot(r.Context())
	if err != nil {
		s.writeBadGatewayError(w, r, "load compiled config for test notification failed", err)
		return
	}
	objs, err := snap.parsedObjects()
	if err != nil || objs == nil {
		s.writeInternalError(w, r, "parse compiled config for test notification failed", err)
		return
	}

	contact, hasContact := objs.contactsByName[contactName]
	if !hasContact {
		writeProblemReq(w, r, http.StatusNotFound, "not_found", "contact not found")
		return
	}

	sel, errStatus, errDetail := selectTestNotificationCommand(contact, req.CommandName, req.Channel, req.ServiceDesc, objs.commandsByName, objs.waysByName)
	if errStatus != 0 {
		code := "invalid_input"
		if errStatus == http.StatusNotFound {
			code = "not_found"
		}
		writeProblemReq(w, r, errStatus, code, errDetail)
		return
	}

	actor := currentActor(r)
	now := s.nowTime().UTC()
	objType, hostName, serviceDesc, stateStr := testNotificationTarget(req)
	msg := formatTestNotificationMessage(req.Message)

	hostObj := domain.Host{Name: hostName, Alias: hostName, Address: "127.0.0.1"}
	hostSt := domain.HostStatus{Name: hostName, State: domain.HostUp, StateType: domain.StateHard, Output: msg}
	var (
		svcObj *domain.Service
		svcSt  *domain.ServiceStatus
	)
	if objType == domain.ObjectService {
		svcObj = &domain.Service{HostName: hostName, Description: serviceDesc}
		svcSt = &domain.ServiceStatus{HostName: hostName, Description: serviceDesc, State: domain.ServiceOK, StateType: domain.StateHard, Output: msg}
	}

	macroCtx := macro.Context{
		GlobalSettings:         &objs.Settings,
		Host:                   &hostObj,
		HostStatus:             &hostSt,
		Service:                svcObj,
		ServiceStatus:          svcSt,
		Contact:                &contact,
		TimePeriods:            objs.tpEval,
		NotificationType:       domain.NotificationCustom,
		NotificationComment:    msg,
		NotificationAuthor:     actor,
		NotificationAuthorName: actor,
		Args:                   sel.args,
		Now:                    now,
		IllegalChars:           objs.Settings.IllegalMacroOutputChars,
	}

	argv, err := macro.ResolveArgs(sel.commandLine, macroCtx)
	if err != nil {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_command", "failed to tokenize configured notification command")
		return
	}
	resolvedChannel := "notify_log"
	if len(argv) > 0 {
		resolvedChannel = classifyNotifierToken(argv[0])
	}
	if !isSafeBuiltinNotifierChannel(resolvedChannel) {
		writeProblemReq(w, r, http.StatusBadRequest, "disallowed_channel", "configured command does not resolve to a safe builtin notification channel")
		return
	}

	sendCtx, cancel := context.WithTimeout(r.Context(), testNotificationTimeout)
	defer cancel()

	notifReq := domain.NotificationRequest{
		ID:               "test-" + uuid.New().String(),
		Kind:             domain.NotificationKindNotification,
		ObjectType:       objType,
		HostName:         hostName,
		ServiceDesc:      serviceDesc,
		NotificationType: domain.NotificationCustom,
		State:            stateStr,
		Output:           msg,
		ContactName:      contact.Name,
		ContactEmail:     contact.Email,
		CommandName:      sel.name,
		Command:          sel.spec,
		CommandArgs:      argv,
		Author:           actor,
		Comment:          msg,
		Timeout:          testNotificationTimeout,
		CreatedAt:        now,
	}

	started := time.Now()
	result := s.testNotifier.Send(sendCtx, notifReq)
	latencyMs := domain.RoundMillis(float64(time.Since(started).Microseconds()) / 1000.0)

	resp := NotificationTestResponse{
		OK:          result.Success,
		ContactName: contact.Name,
		Command:     redactSecretString(sel.name),
		Channel:     resolvedChannel,
		LatencyMs:   latencyMs,
		Output:      sanitizeTestNotificationDiagnostic(result.Output),
		Error:       sanitizeTestNotificationDiagnostic(result.Error),
	}

	s.audit(r.Context(), actor, "TEST_NOTIFICATION", contact.Name, mustJSON(resp))
	writeJSON(w, http.StatusOK, resp)
}
