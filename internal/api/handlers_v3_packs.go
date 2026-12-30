// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/packs"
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
	var optBody struct {
		ExpectedSHA256 string `json:"expected_sha256"`
	}
	if r.Body != nil {
		if decErr := decodeJSONWithWriter(w, r, &optBody); decErr != nil && !errors.Is(decErr, io.EOF) {
			writeDecodeError(w, r, decErr)
			return
		}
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
	resp, savedPath, saved := s.commitConfigFileWrite(w, r, cf, configWriteInput{
		Path:               relPath,
		Content:            content,
		Author:             actor,
		Message:            msg,
		BodyExpectedSHA256: optBody.ExpectedSHA256,
		ActionVerb:         "installing pack",
		RevisionLabel:      "pack install",
	})
	if !saved {
		return
	}
	s.audit(r.Context(), actor, "INSTALL_PACK", name, mustJSON(map[string]any{
		"pack":        name,
		"path":        savedPath,
		"sha256":      resp.SHA256,
		"config_hash": resp.ConfigHash,
	}))
	out := map[string]any{
		"ok":          true,
		"pack":        name,
		"path":        savedPath,
		"config_hash": resp.ConfigHash,
		"message":     resp.Message,
	}
	if resp.SHA256 != "" {
		out["sha256"] = resp.SHA256
	}
	writeJSON(w, http.StatusOK, out)
}
