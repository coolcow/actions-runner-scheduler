package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/coolcow/actions-runner-scheduler/internal/central"
	"github.com/coolcow/actions-runner-scheduler/internal/view"
)

// The configuration the overview keeps for its machines (coordinator in view.json, README.md
// "Configure in one place"). Every operation needs level admin: the configuration decides what
// runs on the machines.

// ConfigHosts is the answer of GET /api/v1/config/hosts.
type ConfigHosts struct {
	// Hosts are the machines the overview keeps a configuration for.
	Hosts []string `json:"hosts"`
}

// ConfigDocument is a machine's configuration (a host.json without the machine's own
// settings) or the file of shared classes ({"classes": [...]}), as read and as written.
type ConfigDocument struct {
	Document any `json:"document"`
}

// ConfigVersion is an earlier state of a configuration.
type ConfigVersion struct {
	// At is when it was made, By who made it (an API client, the page, or the machine itself).
	At       time.Time `json:"at"`
	By       string    `json:"by"`
	Document any       `json:"document"`
}

// ConfigHistory is the answer of the history operations, newest first.
type ConfigHistory struct {
	Versions []ConfigVersion `json:"versions"`
}

// MachineToken is the answer of POST /api/v1/config/hosts/{name}/token: the report token of a
// machine, for its .env (RUNNER_SCHEDULER_REPORT_TOKEN).
type MachineToken struct {
	Host  string `json:"host"`
	Token string `json:"token"`
}

// SetCentral lets the API read and change the configuration kept in store.
func (s *Server) SetCentral(store *central.Store) { s.central = store }

// configRoutes are the configuration's operations, relative to Prefix and to the page's
// PageConfigPrefix alike.
func (s *Server) configRoutes() map[string]map[string]action {
	return map[string]map[string]action{
		"/config/hosts": {"GET": {view.APIAdmin, s.getConfigHosts}},
		"/config/hosts/{name}": {
			"GET": {view.APIAdmin, s.getConfigHost},
			"PUT": {view.APIAdmin, s.putConfigHost},
		},
		"/config/hosts/{name}/history": {"GET": {view.APIAdmin, s.getConfigHostHistory}},
		"/config/hosts/{name}/token":   {"POST": {view.APIAdmin, s.postMachineToken}},
		"/config/classes": {
			"GET": {view.APIAdmin, s.getConfigClasses},
			"PUT": {view.APIAdmin, s.putConfigClasses},
		},
		"/config/classes/history": {"GET": {view.APIAdmin, s.getConfigClassesHistory}},
	}
}

func (s *Server) centralOn(w http.ResponseWriter) bool {
	if s.central == nil {
		fail(w, http.StatusNotImplemented, "not_enabled", `this overview keeps no configuration of its machines ("coordinator" in its view.json)`)
		return false
	}
	return true
}

func raw(b []byte) any {
	if len(b) == 0 {
		return nil
	}
	var v any
	_ = json.Unmarshal(b, &v)
	return v
}

func (s *Server) getConfigHosts(w http.ResponseWriter, _ *http.Request, _ Client) {
	if !s.centralOn(w) {
		return
	}
	names, err := s.central.Hosts()
	if err != nil {
		s.internal(w, err)
		return
	}
	reply(w, http.StatusOK, ConfigHosts{Hosts: append([]string{}, names...)})
}

func (s *Server) internal(w http.ResponseWriter, err error) {
	s.log.Error("configuration not read or written", "error", err)
	fail(w, http.StatusInternalServerError, "internal", "the configuration could not be read or written")
}

func (s *Server) getConfigHost(w http.ResponseWriter, r *http.Request, _ Client) {
	if !s.centralOn(w) {
		return
	}
	name := r.PathValue("name")
	doc, err := s.central.Host(name)
	switch {
	case errors.Is(err, central.ErrNotFound) || (err != nil && !view.ValidHostName(name)):
		fail(w, http.StatusNotFound, "not_found", "no configuration for "+strconv.Quote(name))
	case err != nil:
		s.internal(w, err)
	default:
		reply(w, http.StatusOK, ConfigDocument{Document: raw(doc)})
	}
}

// document reads the body of a PUT: {"document": {...}}.
func document(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	var in struct {
		Document json.RawMessage `json:"document"`
	}
	dec := json.NewDecoder(io.LimitReader(r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil || len(in.Document) == 0 || in.Document[0] != '{' {
		fail(w, http.StatusBadRequest, "invalid", `the body must be {"document": {...}}`)
		return nil, false
	}
	return in.Document, true
}

func (s *Server) putConfigHost(w http.ResponseWriter, r *http.Request, c Client) {
	if !s.centralOn(w) {
		return
	}
	name := r.PathValue("name")
	if !view.ValidHostName(name) {
		fail(w, http.StatusBadRequest, "invalid", strconv.Quote(name)+" is no machine name (lower case, digits, -)")
		return
	}
	doc, ok := document(w, r)
	if !ok {
		return
	}
	_, err := s.central.Host(name)
	created := errors.Is(err, central.ErrNotFound)
	if err := s.central.PutHost(name, doc, c.Name); err != nil {
		fail(w, http.StatusUnprocessableEntity, "invalid", err.Error())
		return
	}
	s.log.Info("configuration of a machine changed", "client", c.Name, "host", name)
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	reply(w, status, ConfigDocument{Document: raw(doc)})
}

func (s *Server) getConfigClasses(w http.ResponseWriter, _ *http.Request, _ Client) {
	if !s.centralOn(w) {
		return
	}
	doc, err := s.central.Classes()
	if err != nil {
		s.internal(w, err)
		return
	}
	if doc == nil {
		doc = []byte(`{"classes": []}`)
	}
	reply(w, http.StatusOK, ConfigDocument{Document: raw(doc)})
}

func (s *Server) putConfigClasses(w http.ResponseWriter, r *http.Request, c Client) {
	if !s.centralOn(w) {
		return
	}
	doc, ok := document(w, r)
	if !ok {
		return
	}
	if err := s.central.PutClasses(doc, c.Name); err != nil {
		fail(w, http.StatusUnprocessableEntity, "invalid", err.Error())
		return
	}
	s.log.Info("shared classes changed", "client", c.Name)
	reply(w, http.StatusOK, ConfigDocument{Document: raw(doc)})
}

func (s *Server) history(w http.ResponseWriter, name string) {
	vs, err := s.central.History(name)
	if err != nil {
		s.internal(w, err)
		return
	}
	out := ConfigHistory{Versions: []ConfigVersion{}}
	for _, v := range vs {
		out.Versions = append(out.Versions, ConfigVersion{At: v.At, By: v.By, Document: raw(v.Doc)})
	}
	reply(w, http.StatusOK, out)
}

func (s *Server) getConfigHostHistory(w http.ResponseWriter, r *http.Request, _ Client) {
	if !s.centralOn(w) {
		return
	}
	name := r.PathValue("name")
	if !view.ValidHostName(name) {
		fail(w, http.StatusNotFound, "not_found", "no configuration for "+strconv.Quote(name))
		return
	}
	s.history(w, name)
}

func (s *Server) getConfigClassesHistory(w http.ResponseWriter, _ *http.Request, _ Client) {
	if !s.centralOn(w) {
		return
	}
	s.history(w, "")
}

func (s *Server) postMachineToken(w http.ResponseWriter, r *http.Request, c Client) {
	name := r.PathValue("name")
	switch {
	case !view.ValidHostName(name) || len(name) > 41:
		fail(w, http.StatusBadRequest, "invalid", strconv.Quote(name)+" is no machine name (lower case, digits, -, at most 41)")
		return
	case slices.Contains(s.cfg.Revoked, name):
		fail(w, http.StatusUnprocessableEntity, "invalid", strconv.Quote(name)+" is revoked in view.json; pick another name")
		return
	}
	s.log.Info("report token issued", "client", c.Name, "host", name)
	reply(w, http.StatusOK, MachineToken{Host: name, Token: view.HostToken(s.secret, name)})
}

// PageConfigPrefix is where the overview page reads and changes the configuration: one of the
// page's own endpoints, behind the login of the page, not part of the API.
const PageConfigPrefix = "/api/config"

// ConfigPage serves the page's settings (api.pageConfig): the operations of /api/v1/config at
// /api/config, without a token, as the client "page" with level admin. The page sits behind a
// login, and a change must come from the page itself (view.FromPage).
func (s *Server) ConfigPage() http.Handler {
	page := Client{Name: "page", Level: view.APIAdmin}
	mux := http.NewServeMux()
	for path, actions := range s.configRoutes() {
		for method, a := range actions {
			do := a.do
			mux.HandleFunc(method+" "+PageConfigPrefix+strings.TrimPrefix(path, "/config"), func(w http.ResponseWriter, r *http.Request) {
				if method != http.MethodGet && !view.FromPage(r) {
					fail(w, http.StatusForbidden, "forbidden_origin", "only the overview page itself may change the configuration here")
					return
				}
				do(w, r, page)
			})
		}
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		mux.ServeHTTP(w, r)
	})
}
