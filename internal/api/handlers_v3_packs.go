// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/packs"
	"github.com/cepalle/shinken-go/internal/rpc"
)

func (s *Server) handleListPacks(w http.ResponseWriter, r *http.Request) {
	var list []domain.PackManifest
	if s.packs != nil {
		list = s.packs.List()
	} else {
		list = packs.List()
	}
	if cf := s.configFileClient(); cf != nil {
		if files, err := cf.ListConfigFiles(r.Context()); err == nil {
			for i := range list {
				suffix := "pack-" + list[i].Name + ".cfg"
				exact := "packs/" + suffix
				for _, f := range files {
					normalized := strings.ReplaceAll(strings.TrimSpace(f.Path), "\\", "/")
					if normalized == exact || normalized == suffix || strings.HasSuffix(normalized, "/"+suffix) {
						list[i].Installed = true
						break
					}
				}
			}
		}
	}
	writeJSON(w, http.StatusOK, nonNilSlice(list))
}

func (s *Server) handleInstallPack(w http.ResponseWriter, r *http.Request) {
	cf := s.configFileClient()
	if cf == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "broker_unavailable", "config file editor is not supported by broker")
		return
	}
	name := strings.ToLower(strings.TrimSpace(r.PathValue("name")))
	var (
		filename string
		content  string
		ok       bool
	)
	if s.packs != nil {
		filename, content, ok = s.packs.RenderPackFile(name)
	} else {
		filename, content, ok = packs.RenderPackFile(name)
	}
	if !ok {
		writeProblemReq(w, r, http.StatusNotFound, "not_found", fmt.Sprintf("monitoring pack %q not found", name))
		return
	}

	relPath := "packs/" + filename
	actor := currentActor(r)
	msg := "Install monitoring pack " + name
	resp, err := cf.SaveConfigFile(r.Context(), rpc.SaveConfigFileRequest{
		Path:    relPath,
		Content: content,
		Author:  actor,
		Message: msg,
	})
	if err != nil || !resp.OK {
		s.writeConfigRPCError(w, r, relPath, err, resp.Message, false)
		return
	}

	savedPath := resp.Path
	if savedPath == "" {
		savedPath = relPath
	}
	s.saveConfigRevisionBestEffort(r, domain.ConfigRevision{
		Path:            savedPath,
		Content:         content,
		PreviousContent: resp.PreviousContent,
		Author:          actor,
		Message:         msg,
		SHA256:          resp.SHA256,
	}, "pack install")
	s.audit(r.Context(), actor, "INSTALL_PACK", name, mustJSON(map[string]any{
		"pack":        name,
		"path":        savedPath,
		"config_hash": resp.ConfigHash,
	}))
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":          true,
		"pack":        name,
		"path":        savedPath,
		"config_hash": resp.ConfigHash,
		"message":     resp.Message,
	})
}
