// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"net/http"

	"github.com/cepalle/shinken-go/internal/config"
	"github.com/cepalle/shinken-go/internal/store"
)

func (s *Server) handleTopology(w http.ResponseWriter, r *http.Request) {
	topo, err := s.broker.GetTopology(r.Context())
	if err != nil {
		writeProblem(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, topo)
}

func (s *Server) handleImpactGraph(w http.ResponseWriter, r *http.Request) {
	hosts, err := s.store.ListHosts(r.Context(), store.HostFilter{})
	if err != nil {
		writeProblem(w, http.StatusInternalServerError, err.Error())
		return
	}
	services, err := s.store.ListServices(r.Context(), store.ServiceFilter{})
	if err != nil {
		writeProblem(w, http.StatusInternalServerError, err.Error())
		return
	}
	edges, _ := s.broker.GetEdges(r.Context())

	type nodeDTO struct {
		ID                      string `json:"id"`
		ObjectType              string `json:"object_type"`
		HostName                string `json:"host_name"`
		ServiceDesc             string `json:"service_desc,omitempty"`
		Label                   string `json:"label"`
		State                   string `json:"state"`
		IsProblem               bool   `json:"is_problem"`
		IsImpact                bool   `json:"is_impact"`
		IsBPRule                bool   `json:"is_bp_rule"`
		BusinessImpact          int    `json:"business_impact"`
		EffectiveBusinessImpact int    `json:"effective_business_impact"`
		Realm                   string `json:"realm"`
	}

	nodes := make([]nodeDTO, 0, len(hosts)+len(services))
	for _, h := range hosts {
		nodes = append(nodes, nodeDTO{
			ID:                      "host:" + h.Name,
			ObjectType:              "host",
			HostName:                h.Name,
			Label:                   h.Name,
			State:                   h.State.String(),
			IsProblem:               h.IsProblem,
			IsImpact:                h.IsImpact,
			BusinessImpact:          int(h.BusinessImpact),
			EffectiveBusinessImpact: int(h.EffectiveBusinessImpact),
			Realm:                   h.Realm,
		})
	}
	for _, svc := range services {
		nodes = append(nodes, nodeDTO{
			ID:                      "service:" + svc.HostName + "/" + svc.Description,
			ObjectType:              "service",
			HostName:                svc.HostName,
			ServiceDesc:             svc.Description,
			Label:                   svc.Description,
			State:                   svc.State.String(),
			IsProblem:               svc.IsProblem,
			IsImpact:                svc.IsImpact,
			IsBPRule:                svc.BPRule != "",
			BusinessImpact:          int(svc.BusinessImpact),
			EffectiveBusinessImpact: int(svc.EffectiveBusinessImpact),
			Realm:                   svc.Realm,
		})
	}

	type edgeDTO struct {
		From string `json:"from"`
		To   string `json:"to"`
		Kind string `json:"kind"`
	}
	edgeID := func(obj, host, svc string) string {
		if obj == "service" {
			return "service:" + host + "/" + svc
		}
		return "host:" + host
	}
	edgeList := make([]edgeDTO, 0, len(edges))
	for _, e := range edges {
		edgeList = append(edgeList, edgeDTO{
			From: edgeID(string(e.From.ObjectType), e.From.HostName, e.From.ServiceDesc),
			To:   edgeID(string(e.To.ObjectType), e.To.HostName, e.To.ServiceDesc),
			Kind: e.Kind,
		})
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"nodes": nodes,
		"edges": edgeList,
	})
}

func (s *Server) handleGetConfig(w http.ResponseWriter, r *http.Request) {
	objs, err := s.broker.GetConfigObjects(r.Context())
	if err != nil {
		writeProblem(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, objs)
}

func (s *Server) handleValidateConfig(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Filename string `json:"filename"`
		Content  string `json:"content"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeProblem(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.Filename == "" {
		req.Filename = "sandbox.cfg"
	}
	res := config.ValidateText(req.Filename, req.Content)
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleReloadConfig(w http.ResponseWriter, r *http.Request) {
	actor := currentClaims(r).Username
	resp, err := s.broker.TriggerReload(r.Context())
	_ = s.store.AppendAudit(r.Context(), actor, "RELOAD_CONFIG", "arbiter", mustJSON(resp))
	if err != nil {
		writeJSON(w, http.StatusUnprocessableEntity, resp)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}
