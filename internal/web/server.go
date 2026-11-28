package web

import (
	"context"
	"crypto/subtle"
	"embed"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/fanhuadesenlinnn/lazycat-frp-manager/internal/config"
	"github.com/fanhuadesenlinnn/lazycat-frp-manager/internal/logbuf"
	"github.com/fanhuadesenlinnn/lazycat-frp-manager/internal/parser"
	"github.com/fanhuadesenlinnn/lazycat-frp-manager/internal/probe"
	"github.com/fanhuadesenlinnn/lazycat-frp-manager/internal/supervisor"
)

//go:embed assets/*
var assetsFS embed.FS

type Options struct {
	Version      string
	ClientBinary string
	StartedAt    time.Time
	RequireAdmin bool
	TrustIngress bool
	DisableAuth  bool
	LogCapacity  int
}

type managedConn struct {
	mgr  *supervisor.Manager
	logs *logbuf.Ring
}

type ConnectionView struct {
	Config config.PublicConnection `json:"config"`
	Status supervisor.Snapshot     `json:"status"`
}

type Server struct {
	store  *config.Store
	opts   Options
	mux    *http.ServeMux

	mu        sync.Mutex
	conns     map[string]*managedConn
	stateSubs map[chan struct{}]struct{}
}

func New(store *config.Store, opts Options) (*Server, error) {
	if opts.LogCapacity <= 0 {
		opts.LogCapacity = 1000
	}
	s := &Server{
		store:     store,
		opts:      opts,
		mux:       http.NewServeMux(),
		conns:     make(map[string]*managedConn),
		stateSubs: make(map[chan struct{}]struct{}),
	}

	for _, c := range store.List() {
		s.ensureManaged(c.ID)
	}

	s.routes()
	return s, nil
}

func (s *Server) StartAutoConnections() {
	for _, c := range s.store.List() {
		if c.AutoStart && c.IsComplete() {
			mc := s.ensureManaged(c.ID)
			_ = mc.mgr.Start()
		}
	}
}

func (s *Server) Close(ctx context.Context) {
	s.mu.Lock()
	list := make([]*managedConn, 0, len(s.conns))
	for _, mc := range s.conns {
		list = append(list, mc)
	}
	s.mu.Unlock()

	var wg sync.WaitGroup
	for _, mc := range list {
		wg.Add(1)
		go func(m *managedConn) {
			defer wg.Done()
			_ = m.mgr.Close(ctx)
		}(mc)
	}
	wg.Wait()
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Frame-Options", "SAMEORIGIN")
	s.mux.ServeHTTP(w, r)
}

func (s *Server) ensureManaged(id string) *managedConn {
	s.mu.Lock()
	defer s.mu.Unlock()
	if mc, ok := s.conns[id]; ok {
		return mc
	}
	ring := logbuf.New(s.opts.LogCapacity)
	ring.SetSecrets(s.store.Secrets())
	mgr := supervisor.New(func() (supervisor.Spec, error) {
		c, ok := s.store.Get(id)
		if !ok {
			return supervisor.Spec{}, fmt.Errorf("连接 %s 不存在", id)
		}
		if !c.IsComplete() {
			return supervisor.Spec{}, fmt.Errorf("连接配置不完整（需填写 Client ID、密钥、API URL、RPC URL）")
		}
		if s.opts.ClientBinary == "" {
			return supervisor.Spec{}, fmt.Errorf("未找到 frp-panel-client 可执行文件")
		}
		ring.SetSecrets(s.store.Secrets())
		ls := parser.LaunchSpec{
			ClientID:          c.ClientID,
			Secret:            c.ClientSecret,
			APIURL:            c.APIURL,
			RPCURL:            c.RPCURL,
			LogLevel:          c.LogLevel,
			EnableRemoteShell: c.EnableRemoteShell,
			EnableFunctions:   c.EnableFunctions,
		}
		workDir := s.store.WorkDir(id)
		if absDir, err := filepath.Abs(workDir); err == nil {
			workDir = absDir
		}
		env := append(
			ls.Env(),
			"CLIENT_WORKER_WORKERD_WORK_DIR="+filepath.Join(workDir, "workerd"),
			"DEBUG_PROFILER_ENABLED=false",
			"FRPP_RUNTIME_STATUS_FILE="+filepath.Join(workDir, "frpp-runtime.json"),
		)
		return supervisor.Spec{
			Path:            s.opts.ClientBinary,
			Args:            ls.Argv(),
			Env:             env,
			Dir:             workDir,
			WatchdogEnabled: c.WatchdogEnabled,
			WatchdogTimeout: time.Duration(c.WatchdogTimeoutS) * time.Second,
		}, nil
	}, ring, s.broadcastState)

	mc := &managedConn{mgr: mgr, logs: ring}
	s.conns[id] = mc
	return mc
}

func (s *Server) broadcastState() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for ch := range s.stateSubs {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

func (s *Server) subscribeState() (<-chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	s.mu.Lock()
	s.stateSubs[ch] = struct{}{}
	s.mu.Unlock()
	return ch, func() {
		s.mu.Lock()
		delete(s.stateSubs, ch)
		close(ch)
		s.mu.Unlock()
	}
}

func (s *Server) routes() {
	s.mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":         true,
			"version":    s.opts.Version,
			"uptime_sec": int(time.Since(s.opts.StartedAt).Seconds()),
		})
	})

	s.mux.HandleFunc("GET /api/overview", s.withAuth(s.handleOverview))
	s.mux.HandleFunc("GET /api/events", s.withAuth(s.handleStateEvents))
	s.mux.HandleFunc("POST /api/parse-command", s.withAuth(s.handleParseCommand))
	s.mux.HandleFunc("POST /api/probe", s.withAuth(s.handleProbe))

	s.mux.HandleFunc("POST /api/connections", s.withAuth(s.handleCreateConn))
	s.mux.HandleFunc("PUT /api/connections/{id}", s.withAuth(s.handleUpdateConn))
	s.mux.HandleFunc("DELETE /api/connections/{id}", s.withAuth(s.handleDeleteConn))

	s.mux.HandleFunc("POST /api/connections/{id}/start", s.withAuth(s.handleStartConn))
	s.mux.HandleFunc("POST /api/connections/{id}/stop", s.withAuth(s.handleStopConn))
	s.mux.HandleFunc("POST /api/connections/{id}/restart", s.withAuth(s.handleRestartConn))
	s.mux.HandleFunc("GET /api/connections/{id}/logs", s.withAuth(s.handleGetLogs))
	s.mux.HandleFunc("DELETE /api/connections/{id}/logs", s.withAuth(s.handleClearLogs))
	s.mux.HandleFunc("GET /api/connections/{id}/logs/stream", s.withAuth(s.handleLogStream))

	sub, _ := fs.Sub(assetsFS, "assets")
	fileServer := http.FileServer(http.FS(sub))
	s.mux.Handle("/", fileServer)
}

func (s *Server) withAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.opts.DisableAuth {
			next(w, r)
			return
		}
		if s.opts.TrustIngress {
			user := strings.TrimSpace(r.Header.Get("X-HC-User-ID"))
			role := strings.TrimSpace(strings.ToUpper(r.Header.Get("X-HC-User-Role")))
			if user != "" {
				if !s.opts.RequireAdmin || role == "ADMIN" || role == "OWNER" {
					next(w, r)
					return
				}
				writeError(w, http.StatusForbidden, "仅懒猫管理员可操作本应用")
				return
			}
		}
		// Fallback to Bearer token for non-ingress direct loopback access.
		want := s.store.AdminToken()
		got := strings.TrimPrefix(strings.TrimSpace(r.Header.Get("Authorization")), "Bearer ")
		if got == "" {
			got = r.URL.Query().Get("token")
		}
		if want != "" && subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1 {
			next(w, r)
			return
		}
		writeError(w, http.StatusUnauthorized, "未授权访问")
	}
}

func (s *Server) buildOverview() map[string]any {
	list := s.store.List()
	views := make([]ConnectionView, 0, len(list))
	runningCount := 0
	tunnelRunning := 0
	tunnelTotal := 0
	watchdogHeals := 0

	for _, c := range list {
		mc := s.ensureManaged(c.ID)
		st := mc.mgr.Status()
		if st.State == supervisor.StateRunning {
			runningCount++
		}
		tunnelRunning += st.Runtime.Running
		tunnelTotal += st.Runtime.Total
		watchdogHeals += st.WatchdogRestarts
		views = append(views, ConnectionView{
			Config: c.Public(),
			Status: st,
		})
	}

	return map[string]any{
		"version":           s.opts.Version,
		"client_bin_ready":  s.opts.ClientBinary != "",
		"uptime_sec":        int(time.Since(s.opts.StartedAt).Seconds()),
		"summary": map[string]int{
			"total_connections":   len(views),
			"running_connections": runningCount,
			"running_tunnels":     tunnelRunning,
			"total_tunnels":       tunnelTotal,
			"watchdog_heals":      watchdogHeals,
		},
		"connections": views,
	}
}

func (s *Server) handleOverview(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.buildOverview())
}

func (s *Server) handleStateEvents(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "不支持流式推送")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	send := func() {
		payload, _ := json.Marshal(s.buildOverview())
		fmt.Fprintf(w, "event: overview\ndata: %s\n\n", payload)
		flusher.Flush()
	}

	ch, unsub := s.subscribeState()
	defer unsub()

	send()
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-ch:
			send()
		case <-ticker.C:
			send()
		}
	}
}

func (s *Server) handleParseCommand(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Command string `json:"command"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	res, err := parser.ParseCommand(body.Command)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleProbe(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Targets []string `json:"targets"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if len(body.Targets) == 0 || len(body.Targets) > 10 {
		writeError(w, http.StatusBadRequest, "请输入 1 到 10 个探测目标")
		return
	}
	results := make([]probe.Result, len(body.Targets))
	var wg sync.WaitGroup
	for i, t := range body.Targets {
		wg.Add(1)
		go func(idx int, target string) {
			defer wg.Done()
			results[idx] = probe.CheckEndpoint(r.Context(), target)
		}(i, t)
	}
	wg.Wait()
	writeJSON(w, http.StatusOK, map[string]any{"results": results})
}

func (s *Server) handleCreateConn(w http.ResponseWriter, r *http.Request) {
	var req struct {
		config.Connection
		StartNow bool `json:"start_now"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.WatchdogTimeoutS == 0 {
		req.WatchdogTimeoutS = 45
	}
	created, err := s.store.Create(req.Connection)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	mc := s.ensureManaged(created.ID)
	mc.logs.SetSecrets(s.store.Secrets())
	if req.StartNow && created.IsComplete() {
		_ = mc.mgr.Start()
	}
	s.broadcastState()
	writeJSON(w, http.StatusCreated, ConnectionView{
		Config: created.Public(),
		Status: mc.mgr.Status(),
	})
}

func (s *Server) handleUpdateConn(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req struct {
		config.Connection
		RestartNow bool `json:"restart_now"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	updated, err := s.store.Update(id, req.Connection)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	mc := s.ensureManaged(updated.ID)
	mc.logs.SetSecrets(s.store.Secrets())
	if req.RestartNow && updated.IsComplete() {
		_ = mc.mgr.Restart(r.Context(), "配置更新")
	}
	s.broadcastState()
	writeJSON(w, http.StatusOK, ConnectionView{
		Config: updated.Public(),
		Status: mc.mgr.Status(),
	})
}

func (s *Server) handleDeleteConn(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	s.mu.Lock()
	mc := s.conns[id]
	delete(s.conns, id)
	s.mu.Unlock()

	if mc != nil {
		_ = mc.mgr.Close(r.Context())
	}
	if err := s.store.Delete(id); err != nil {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	s.broadcastState()
	writeJSON(w, http.StatusOK, map[string]any{"deleted": id})
}

func (s *Server) handleStartConn(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if _, ok := s.store.Get(id); !ok {
		writeError(w, http.StatusNotFound, "连接不存在")
		return
	}
	mc := s.ensureManaged(id)
	if err := mc.mgr.Start(); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, mc.mgr.Status())
}

func (s *Server) handleStopConn(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if _, ok := s.store.Get(id); !ok {
		writeError(w, http.StatusNotFound, "连接不存在")
		return
	}
	mc := s.ensureManaged(id)
	if err := mc.mgr.Stop(r.Context()); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, mc.mgr.Status())
}

func (s *Server) handleRestartConn(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if _, ok := s.store.Get(id); !ok {
		writeError(w, http.StatusNotFound, "连接不存在")
		return
	}
	mc := s.ensureManaged(id)
	if err := mc.mgr.Restart(r.Context(), "手动重启"); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, mc.mgr.Status())
}

func (s *Server) handleGetLogs(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if _, ok := s.store.Get(id); !ok {
		writeError(w, http.StatusNotFound, "连接不存在")
		return
	}
	mc := s.ensureManaged(id)
	writeJSON(w, http.StatusOK, map[string]any{"entries": mc.logs.Snapshot(500)})
}

func (s *Server) handleClearLogs(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if _, ok := s.store.Get(id); !ok {
		writeError(w, http.StatusNotFound, "连接不存在")
		return
	}
	mc := s.ensureManaged(id)
	mc.logs.Clear()
	writeJSON(w, http.StatusOK, map[string]any{"cleared": true})
}

func (s *Server) handleLogStream(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if _, ok := s.store.Get(id); !ok {
		writeError(w, http.StatusNotFound, "连接不存在")
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "不支持流式日志")
		return
	}
	mc := s.ensureManaged(id)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	ch, unsub := mc.logs.Subscribe()
	defer unsub()

	initPayload, _ := json.Marshal(mc.logs.Snapshot(200))
	fmt.Fprintf(w, "event: init\ndata: %s\n\n", initPayload)
	flusher.Flush()

	keepalive := time.NewTicker(20 * time.Second)
	defer keepalive.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case entry, ok := <-ch:
			if !ok {
				return
			}
			line, _ := json.Marshal(entry)
			fmt.Fprintf(w, "event: log\ndata: %s\n\n", line)
			flusher.Flush()
		case <-keepalive.C:
			fmt.Fprint(w, ": ping\n\n")
			flusher.Flush()
		}
	}
}

func decodeJSON(r *http.Request, dst any) error {
	dec := json.NewDecoder(io.LimitReader(r.Body, 1<<20))
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("请求 JSON 无效: %w", err)
	}
	return nil
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}
