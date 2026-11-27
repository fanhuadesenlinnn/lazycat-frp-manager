package supervisor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/fanhuadesenlinnn/lazycat-frp-manager/internal/logbuf"
)

type State string

const (
	StateStopped  State = "stopped"
	StateStarting State = "starting"
	StateRunning  State = "running"
	StateBackoff  State = "backoff"
	StateStopping State = "stopping"
)

type Spec struct {
	Path             string
	Args             []string
	Env              []string
	Dir              string
	WatchdogEnabled  bool
	WatchdogTimeout  time.Duration
}

type TunnelInfo struct {
	ClientID string `json:"client_id"`
	ServerID string `json:"server_id"`
	Name     string `json:"name"`
	Status   string `json:"status"`
}

type RuntimeReport struct {
	Fresh         bool         `json:"fresh"`
	Message       string       `json:"message"`
	PID           int          `json:"pid"`
	At            time.Time    `json:"at"`
	RPCRegistered bool         `json:"rpc_registered"`
	Total         int          `json:"total"`
	Running       int          `json:"running"`
	Tunnels       []TunnelInfo `json:"tunnels,omitempty"`
}

type ExitInfo struct {
	Code     int       `json:"code"`
	Signal   string    `json:"signal"`
	At       time.Time `json:"at"`
	UptimeMS int64     `json:"uptime_ms"`
	Error    string    `json:"error"`
}

type Snapshot struct {
	State             State         `json:"state"`
	PID               int           `json:"pid"`
	StartedAt         time.Time     `json:"started_at"`
	Restarts          int           `json:"restarts"`
	WatchdogRestarts  int           `json:"watchdog_restarts"`
	LastWatchdogAt    time.Time     `json:"last_watchdog_at,omitempty"`
	LastWatchdogCause string        `json:"last_watchdog_cause,omitempty"`
	NextRestartAt     time.Time     `json:"next_restart_at,omitempty"`
	LastExit          *ExitInfo     `json:"last_exit,omitempty"`
	LastError         string        `json:"last_error,omitempty"`
	Runtime           RuntimeReport `json:"runtime"`
}

// Manager supervises one frp-panel client process with an active health watchdog.
type Manager struct {
	ops          sync.Mutex
	mu           sync.Mutex
	specProvider func() (Spec, error)
	logs         *logbuf.Ring
	onChange     func()

	state             State
	cmd               *exec.Cmd
	done              chan struct{}
	pid               int
	workDir           string
	startedAt         time.Time
	restarts          int
	watchdogRestarts  int
	lastWatchdogAt    time.Time
	lastWatchdogCause string
	backoff           time.Duration
	nextRestart       time.Time
	lastExit          *ExitInfo
	lastErr           string
	manualStop        bool
	closed            bool
	restartTimer      *time.Timer

	watchdogEnabled  bool
	watchdogTimeout  time.Duration
	unhealthySince   time.Time
	watchdogStop     chan struct{}
}

const (
	baseBackoff = 2 * time.Second
	maxBackoff  = 30 * time.Second
	stableAfter = 60 * time.Second
	termTimeout = 6 * time.Second
	gracePeriod = 20 * time.Second
)

func New(specProvider func() (Spec, error), logs *logbuf.Ring, onChange func()) *Manager {
	m := &Manager{
		specProvider: specProvider,
		logs:         logs,
		onChange:     onChange,
		state:        StateStopped,
		backoff:      baseBackoff,
		watchdogStop: make(chan struct{}),
	}
	go m.watchdogLoop()
	return m
}

func (m *Manager) notify() {
	if m.onChange != nil {
		m.onChange()
	}
}

func (m *Manager) Start() error {
	m.ops.Lock()
	defer m.ops.Unlock()

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return errors.New("管理器已关闭")
	}
	if m.state == StateRunning || m.state == StateStarting {
		m.mu.Unlock()
		return errors.New("客户端已在运行")
	}
	m.manualStop = false
	m.cancelTimerLocked()
	m.backoff = baseBackoff
	m.unhealthySince = time.Time{}
	err := m.startLocked()
	m.mu.Unlock()

	m.notify()
	return err
}

func (m *Manager) Restart(ctx context.Context, reason string) error {
	m.ops.Lock()
	defer m.ops.Unlock()

	if reason != "" && m.logs != nil {
		m.logs.Append("warn", "触发重启："+reason)
	}
	if err := m.stopLocked(ctx); err != nil {
		return err
	}

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return errors.New("管理器已关闭")
	}
	m.manualStop = false
	m.cancelTimerLocked()
	m.backoff = baseBackoff
	m.unhealthySince = time.Time{}
	err := m.startLocked()
	m.mu.Unlock()

	m.notify()
	return err
}

func (m *Manager) Stop(ctx context.Context) error {
	m.ops.Lock()
	defer m.ops.Unlock()
	err := m.stopLocked(ctx)
	m.notify()
	return err
}

func (m *Manager) Close(ctx context.Context) error {
	m.ops.Lock()
	defer m.ops.Unlock()

	m.mu.Lock()
	if !m.closed {
		m.closed = true
		close(m.watchdogStop)
	}
	m.mu.Unlock()

	err := m.stopLocked(ctx)
	m.notify()
	return err
}

func (m *Manager) startLocked() error {
	spec, err := m.specProvider()
	if err != nil {
		m.state = StateStopped
		m.lastErr = err.Error()
		if m.logs != nil {
			m.logs.Append("error", "启动前校验失败："+err.Error())
		}
		return err
	}
	if spec.Dir != "" {
		if err := os.MkdirAll(spec.Dir, 0o700); err != nil {
			m.state = StateStopped
			m.lastErr = err.Error()
			return err
		}
	}

	cmd := exec.Command(spec.Path, spec.Args...)
	cmd.Dir = spec.Dir
	cmd.Env = append(os.Environ(), spec.Env...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if m.logs != nil {
		cmd.Stdout = m.logs
		cmd.Stderr = m.logs
	} else {
		cmd.Stdout = io.Discard
		cmd.Stderr = io.Discard
	}

	m.state = StateStarting
	m.lastErr = ""
	if err := cmd.Start(); err != nil {
		m.state = StateStopped
		m.lastErr = err.Error()
		if m.logs != nil {
			m.logs.Append("error", "拉起客户端进程失败："+err.Error())
		}
		return err
	}

	done := make(chan struct{})
	m.cmd = cmd
	m.done = done
	m.pid = cmd.Process.Pid
	m.workDir = spec.Dir
	m.startedAt = time.Now()
	m.state = StateRunning
	m.watchdogEnabled = spec.WatchdogEnabled
	if spec.WatchdogTimeout <= 0 {
		m.watchdogTimeout = 45 * time.Second
	} else {
		m.watchdogTimeout = spec.WatchdogTimeout
	}
	m.unhealthySince = time.Time{}

	if m.logs != nil {
		m.logs.Append("info", fmt.Sprintf("客户端已启动 (PID %d)", m.pid))
	}

	go m.waitChild(cmd, done, m.startedAt)
	return nil
}

func (m *Manager) waitChild(cmd *exec.Cmd, done chan struct{}, startedAt time.Time) {
	err := cmd.Wait()
	close(done)

	uptime := time.Since(startedAt)
	exitInfo := &ExitInfo{
		At:       time.Now(),
		UptimeMS: uptime.Milliseconds(),
	}
	if err != nil {
		exitInfo.Error = err.Error()
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			exitInfo.Code = ee.ExitCode()
			if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
				exitInfo.Signal = ws.Signal().String()
			}
		}
	}

	m.mu.Lock()
	if m.cmd != cmd {
		m.mu.Unlock()
		return
	}
	m.cmd = nil
	m.pid = 0
	m.lastExit = exitInfo
	m.unhealthySince = time.Time{}

	if m.closed || m.manualStop {
		m.state = StateStopped
		m.nextRestart = time.Time{}
		m.mu.Unlock()
		m.notify()
		return
	}

	if uptime >= stableAfter {
		m.backoff = baseBackoff
	}
	delay := m.backoff + time.Duration(rand.Int63n(int64(time.Second)))
	m.backoff *= 2
	if m.backoff > maxBackoff {
		m.backoff = maxBackoff
	}
	m.restarts++
	m.state = StateBackoff
	m.nextRestart = time.Now().Add(delay)
	if exitInfo.Error != "" {
		m.lastErr = exitInfo.Error
	}
	if m.logs != nil {
		m.logs.Append("warn", fmt.Sprintf("进程异常退出（运行 %s），%s 后自动重连", uptime.Round(time.Second), delay.Round(time.Millisecond*100)))
	}
	m.restartTimer = time.AfterFunc(delay, func() {
		m.ops.Lock()
		defer m.ops.Unlock()
		m.mu.Lock()
		if m.closed || m.manualStop || m.state != StateBackoff {
			m.mu.Unlock()
			return
		}
		_ = m.startLocked()
		m.mu.Unlock()
		m.notify()
	})
	m.mu.Unlock()
	m.notify()
}

func (m *Manager) stopLocked(ctx context.Context) error {
	m.mu.Lock()
	m.manualStop = true
	m.cancelTimerLocked()
	cmd, done := m.cmd, m.done
	if cmd == nil || cmd.Process == nil {
		m.state = StateStopped
		m.pid = 0
		m.nextRestart = time.Time{}
		m.mu.Unlock()
		return nil
	}
	m.state = StateStopping
	m.mu.Unlock()

	// Terminate the entire process group cleanly.
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)

	select {
	case <-done:
	case <-time.After(termTimeout):
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		select {
		case <-done:
		case <-time.After(3 * time.Second):
		}
	case <-ctx.Done():
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}

	m.mu.Lock()
	m.state = StateStopped
	m.pid = 0
	m.cmd = nil
	m.nextRestart = time.Time{}
	m.unhealthySince = time.Time{}
	m.mu.Unlock()
	if m.logs != nil {
		m.logs.Append("info", "客户端已停止")
	}
	return nil
}

func (m *Manager) cancelTimerLocked() {
	if m.restartTimer != nil {
		m.restartTimer.Stop()
		m.restartTimer = nil
	}
}

// watchdogLoop checks whether a running child process is silently stalled
// (e.g. half-open WSS/gRPC session or expired frpp-runtime.json) and heals it.
func (m *Manager) watchdogLoop() {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-m.watchdogStop:
			return
		case now := <-ticker.C:
			m.checkWatchdog(now)
		}
	}
}

func (m *Manager) checkWatchdog(now time.Time) {
	m.mu.Lock()
	if m.closed || m.manualStop || m.state != StateRunning || !m.watchdogEnabled {
		m.unhealthySince = time.Time{}
		m.mu.Unlock()
		return
	}
	if now.Sub(m.startedAt) < gracePeriod {
		m.unhealthySince = time.Time{}
		m.mu.Unlock()
		return
	}
	pid := m.pid
	workDir := m.workDir
	timeout := m.watchdogTimeout
	m.mu.Unlock()

	report := readRuntimeReport(workDir, StateRunning, pid, now)
	cause := ""
	switch {
	case !report.Fresh:
		cause = "心跳状态报告缺失或已过期（可能存在连接假死）"
	case !report.RPCRegistered:
		cause = "Master RPC 未注册或会话已中断"
	case report.Total > 0 && report.Running == 0:
		cause = fmt.Sprintf("全部 %d 条隧道均未处于运行状态", report.Total)
	}

	m.mu.Lock()
	if m.state != StateRunning || m.pid != pid {
		m.unhealthySince = time.Time{}
		m.mu.Unlock()
		return
	}
	if cause == "" {
		m.unhealthySince = time.Time{}
		m.mu.Unlock()
		return
	}
	if m.unhealthySince.IsZero() {
		m.unhealthySince = now
		m.mu.Unlock()
		return
	}
	elapsed := now.Sub(m.unhealthySince)
	if elapsed < timeout {
		m.mu.Unlock()
		return
	}
	m.watchdogRestarts++
	m.lastWatchdogAt = now
	m.lastWatchdogCause = cause
	m.unhealthySince = time.Time{}
	m.mu.Unlock()

	if m.logs != nil {
		m.logs.Append("warn", fmt.Sprintf("看门狗自愈触发（异常持续 %s）：%s，正在自动重建连接", elapsed.Round(time.Second), cause))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	_ = m.Restart(ctx, "")
}

func (m *Manager) Status() Snapshot {
	m.mu.Lock()
	snap := Snapshot{
		State:             m.state,
		PID:               m.pid,
		StartedAt:         m.startedAt,
		Restarts:          m.restarts,
		WatchdogRestarts:  m.watchdogRestarts,
		LastWatchdogAt:    m.lastWatchdogAt,
		LastWatchdogCause: m.lastWatchdogCause,
		NextRestartAt:     m.nextRestart,
		LastExit:          m.lastExit,
		LastError:         m.lastErr,
	}
	workDir := m.workDir
	m.mu.Unlock()

	snap.Runtime = readRuntimeReport(workDir, snap.State, snap.PID, time.Now())
	return snap
}

func readRuntimeReport(workDir string, state State, pid int, now time.Time) RuntimeReport {
	if state != StateRunning || pid <= 0 {
		return RuntimeReport{Message: "客户端未运行"}
	}
	if workDir == "" {
		return RuntimeReport{Message: "等待工作目录初始化"}
	}
	path := filepath.Join(workDir, "frpp-runtime.json")
	f, err := os.Open(path)
	if err != nil {
		return RuntimeReport{Message: "等待客户端写入运行态报告"}
	}
	defer f.Close()

	var report RuntimeReport
	if err := json.NewDecoder(io.LimitReader(f, 1<<20)).Decode(&report); err != nil {
		return RuntimeReport{Message: "状态报告解析失败"}
	}
	age := now.Sub(report.At)
	if report.PID != pid || age > 25*time.Second || age < -5*time.Second {
		return RuntimeReport{Message: "状态报告已过期，等待心跳刷新"}
	}
	report.Fresh = true
	report.Total = len(report.Tunnels)
	for _, t := range report.Tunnels {
		if t.Status == "running" {
			report.Running++
		}
	}
	if report.RPCRegistered {
		report.Message = "RPC 在线，隧道状态实时同步"
	} else {
		report.Message = "进程运行中，正在等待 Master RPC 注册"
	}
	return report
}
