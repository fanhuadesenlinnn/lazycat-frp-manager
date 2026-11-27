package config

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

const (
	MaxConnections = 32
	configFileName = "config.json"
)

var idPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)

// Connection describes a single frp-panel client profile.
type Connection struct {
	ID                string    `json:"id"`
	Name              string    `json:"name"`
	ClientID          string    `json:"client_id"`
	ClientSecret      string    `json:"client_secret"`
	APIURL            string    `json:"api_url"`
	RPCURL            string    `json:"rpc_url"`
	LogLevel          string    `json:"log_level"`
	AutoStart         bool      `json:"auto_start"`
	WatchdogEnabled   bool      `json:"watchdog_enabled"`
	WatchdogTimeoutS  int       `json:"watchdog_timeout_s"`
	EnableRemoteShell bool      `json:"enable_remote_shell"`
	EnableFunctions   bool      `json:"enable_functions"`
	CreatedAt         time.Time `json:"created_at"`
	UpdatedAt         time.Time `json:"updated_at"`
}

// PublicConnection is the redacted representation returned to the UI.
type PublicConnection struct {
	ID                string    `json:"id"`
	Name              string    `json:"name"`
	ClientID          string    `json:"client_id"`
	HasSecret         bool      `json:"has_secret"`
	SecretLength      int       `json:"secret_length"`
	APIURL            string    `json:"api_url"`
	RPCURL            string    `json:"rpc_url"`
	LogLevel          string    `json:"log_level"`
	AutoStart         bool      `json:"auto_start"`
	WatchdogEnabled   bool      `json:"watchdog_enabled"`
	WatchdogTimeoutS  int       `json:"watchdog_timeout_s"`
	EnableRemoteShell bool      `json:"enable_remote_shell"`
	EnableFunctions   bool      `json:"enable_functions"`
	Configured        bool      `json:"configured"`
	CreatedAt         time.Time `json:"created_at"`
	UpdatedAt         time.Time `json:"updated_at"`
}

func (c Connection) Public() PublicConnection {
	return PublicConnection{
		ID:                c.ID,
		Name:              c.Name,
		ClientID:          c.ClientID,
		HasSecret:         c.ClientSecret != "",
		SecretLength:      len([]rune(c.ClientSecret)),
		APIURL:            c.APIURL,
		RPCURL:            c.RPCURL,
		LogLevel:          c.LogLevel,
		AutoStart:         c.AutoStart,
		WatchdogEnabled:   c.WatchdogEnabled,
		WatchdogTimeoutS:  c.WatchdogTimeoutS,
		EnableRemoteShell: c.EnableRemoteShell,
		EnableFunctions:   c.EnableFunctions,
		Configured:        c.IsComplete(),
		CreatedAt:         c.CreatedAt,
		UpdatedAt:         c.UpdatedAt,
	}
}

func (c Connection) IsComplete() bool {
	return strings.TrimSpace(c.ClientID) != "" &&
		strings.TrimSpace(c.ClientSecret) != "" &&
		strings.TrimSpace(c.APIURL) != "" &&
		strings.TrimSpace(c.RPCURL) != ""
}

func (c *Connection) Normalize() error {
	c.ID = strings.TrimSpace(strings.ToLower(c.ID))
	c.Name = strings.TrimSpace(c.Name)
	c.ClientID = strings.TrimSpace(c.ClientID)
	c.ClientSecret = strings.TrimSpace(c.ClientSecret)
	c.APIURL = strings.TrimSpace(c.APIURL)
	c.RPCURL = strings.TrimSpace(c.RPCURL)
	c.LogLevel = strings.ToLower(strings.TrimSpace(c.LogLevel))

	if c.Name == "" {
		c.Name = c.ClientID
	}
	if c.Name == "" {
		c.Name = "未命名连接"
	}
	if len([]rune(c.Name)) > 48 {
		return errors.New("连接名称不能超过 48 个字符")
	}

	switch c.LogLevel {
	case "", "info":
		c.LogLevel = "info"
	case "debug", "warn", "error":
	default:
		return fmt.Errorf("不支持的日志级别：%s", c.LogLevel)
	}

	if c.WatchdogTimeoutS == 0 {
		c.WatchdogTimeoutS = 45
	}
	if c.WatchdogTimeoutS < 20 || c.WatchdogTimeoutS > 600 {
		return errors.New("看门狗超时必须在 20 到 600 秒之间")
	}

	if c.APIURL != "" {
		u, err := url.Parse(c.APIURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return fmt.Errorf("API URL 格式无效：%s（需以 http:// 或 https:// 开头）", c.APIURL)
		}
	}
	if c.RPCURL != "" {
		u, err := url.Parse(c.RPCURL)
		if err != nil || (u.Scheme != "ws" && u.Scheme != "wss" && u.Scheme != "grpc" && u.Scheme != "grpcs") || u.Host == "" {
			return fmt.Errorf("RPC URL 格式无效：%s（支持 wss://、ws://、grpc://、grpcs://）", c.RPCURL)
		}
	}
	return nil
}

// File is the on-disk JSON schema.
type File struct {
	Version     int          `json:"version"`
	AdminToken  string       `json:"admin_token"`
	Connections []Connection `json:"connections"`
}

// Store provides thread-safe atomic persistence.
type Store struct {
	mu   sync.RWMutex
	dir  string
	path string
	data File
}

// Open loads or initializes config.json in dir.
func Open(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("创建数据目录失败: %w", err)
	}
	s := &Store{
		dir:  dir,
		path: filepath.Join(dir, configFileName),
		data: File{Version: 1},
	}
	raw, err := os.ReadFile(s.path)
	if err != nil {
		if !os.IsNotExist(err) {
			return nil, fmt.Errorf("读取配置失败: %w", err)
		}
		if err := s.ensureTokenLocked(); err != nil {
			return nil, err
		}
		if err := s.saveLocked(); err != nil {
			return nil, err
		}
		return s, nil
	}
	if err := json.Unmarshal(raw, &s.data); err != nil {
		return nil, fmt.Errorf("解析配置失败: %w", err)
	}
	if s.data.Version == 0 {
		s.data.Version = 1
	}
	if err := s.ensureTokenLocked(); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *Store) ensureTokenLocked() error {
	if s.data.AdminToken != "" {
		return nil
	}
	buf := make([]byte, 24)
	if _, err := rand.Read(buf); err != nil {
		return err
	}
	s.data.AdminToken = hex.EncodeToString(buf)
	return nil
}

func (s *Store) AdminToken() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.data.AdminToken
}

func (s *Store) SetAdminTokenIfEmpty(token string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.data.AdminToken == "" && token != "" {
		s.data.AdminToken = token
		return s.saveLocked()
	}
	return nil
}

func (s *Store) List() []Connection {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Connection, len(s.data.Connections))
	copy(out, s.data.Connections)
	return out
}

func (s *Store) Get(id string) (Connection, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, c := range s.data.Connections {
		if c.ID == id {
			return c, true
		}
	}
	return Connection{}, false
}

func (s *Store) Secrets() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]string, 0, len(s.data.Connections)+1)
	if s.data.AdminToken != "" {
		out = append(out, s.data.AdminToken)
	}
	for _, c := range s.data.Connections {
		if c.ClientSecret != "" {
			out = append(out, c.ClientSecret)
		}
	}
	return out
}

func (s *Store) WorkDir(id string) string {
	return filepath.Join(s.dir, "connections", id)
}

// Create adds a new connection profile.
func (s *Store) Create(c Connection) (Connection, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if len(s.data.Connections) >= MaxConnections {
		return Connection{}, fmt.Errorf("最多支持 %d 个连接", MaxConnections)
	}
	if err := c.Normalize(); err != nil {
		return Connection{}, err
	}
	if c.ID == "" {
		c.ID = s.generateIDLocked()
	} else if !idPattern.MatchString(c.ID) {
		return Connection{}, errors.New("连接 ID 只能包含小写字母、数字、下划线或连字符")
	}
	for _, existing := range s.data.Connections {
		if existing.ID == c.ID {
			return Connection{}, fmt.Errorf("连接 ID %q 已存在", c.ID)
		}
	}
	now := time.Now()
	c.CreatedAt = now
	c.UpdatedAt = now
	s.data.Connections = append(s.data.Connections, c)
	if err := s.saveLocked(); err != nil {
		return Connection{}, err
	}
	return c, nil
}

// Update modifies an existing connection profile. If incoming ClientSecret is empty,
// the previously stored secret is preserved unless clearSecret is true.
func (s *Store) Update(id string, incoming Connection) (Connection, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	idx := -1
	for i, c := range s.data.Connections {
		if c.ID == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		return Connection{}, fmt.Errorf("连接 %q 不存在", id)
	}

	prev := s.data.Connections[idx]
	incoming.ID = prev.ID
	incoming.CreatedAt = prev.CreatedAt
	if strings.TrimSpace(incoming.ClientSecret) == "" {
		incoming.ClientSecret = prev.ClientSecret
	}
	if err := incoming.Normalize(); err != nil {
		return Connection{}, err
	}
	incoming.UpdatedAt = time.Now()
	s.data.Connections[idx] = incoming
	if err := s.saveLocked(); err != nil {
		return Connection{}, err
	}
	return incoming, nil
}

// Delete removes a connection profile.
func (s *Store) Delete(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	idx := -1
	for i, c := range s.data.Connections {
		if c.ID == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		return fmt.Errorf("连接 %q 不存在", id)
	}
	s.data.Connections = append(s.data.Connections[:idx], s.data.Connections[idx+1:]...)
	if err := s.saveLocked(); err != nil {
		return err
	}
	_ = os.RemoveAll(s.WorkDir(id))
	return nil
}

func (s *Store) generateIDLocked() string {
	for i := 0; i < 16; i++ {
		buf := make([]byte, 4)
		_, _ = rand.Read(buf)
		cand := "conn-" + hex.EncodeToString(buf)
		dup := false
		for _, c := range s.data.Connections {
			if c.ID == cand {
				dup = true
				break
			}
		}
		if !dup {
			return cand
		}
	}
	return fmt.Sprintf("conn-%d", time.Now().UnixNano())
}

func (s *Store) saveLocked() error {
	encoded, err := json.MarshalIndent(s.data, "", "  ")
	if err != nil {
		return err
	}
	encoded = append(encoded, '\n')
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, encoded, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}
