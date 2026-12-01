package parser

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// Result holds structured fields parsed from a pasted frp-panel client command.
type Result struct {
	ClientID       string   `json:"client_id"`
	Secret         string   `json:"secret,omitempty"`
	SecretDetected bool     `json:"secret_detected"`
	SecretLength   int      `json:"secret_length"`
	APIURL         string   `json:"api_url"`
	RPCURL         string   `json:"rpc_url"`
	Warnings       []string `json:"warnings,omitempty"`
	Missing        []string `json:"missing,omitempty"`
}

// LaunchSpec builds safe argv and env for starting frp-panel client.
type LaunchSpec struct {
	ClientID          string
	Secret            string
	APIURL            string
	RPCURL            string
	LogLevel          string
	EnableRemoteShell bool
	EnableFunctions   bool
}

// Argv returns validated arguments without exposing Secret in process args.
func (l LaunchSpec) Argv() []string {
	return []string{
		"client",
		"--id=" + l.ClientID,
		"--api-url=" + l.APIURL,
		"--rpc-url=" + l.RPCURL,
	}
}

// Env passes sensitive secret and explicit security feature flags via environment.
func (l LaunchSpec) Env() []string {
	level := l.LogLevel
	if level == "" {
		level = "info"
	}
	return []string{
		"CLIENT_ID=" + l.ClientID,
		"CLIENT_SECRET=" + l.Secret,
		"CLIENT_API_URL=" + l.APIURL,
		"CLIENT_RPC_URL=" + l.RPCURL,
		"LOGGER_DEFAULT_LOGGER_LEVEL=" + level,
		"LOGGER_FRP_LOGGER_LEVEL=" + level,
		"CLIENT_FEATURES_ENABLE_REMOTE_SHELL=" + strconv.FormatBool(l.EnableRemoteShell),
		"CLIENT_FEATURES_ENABLE_FUNCTIONS=" + strconv.FormatBool(l.EnableFunctions),
		"CLIENT_FEATURES_ENABLE_UPGRADE=false",
	}
}

var ErrShellSyntax = errors.New("检测到 shell 语法（管道、重定向、命令替换或分号），为安全起见已拒绝")

var allowedEnv = map[string]bool{
	"CLIENT_ID":                           true,
	"CLIENT_SECRET":                       true,
	"CLIENT_API_URL":                      true,
	"CLIENT_RPC_URL":                      true,
	"LOGGER_DEFAULT_LOGGER_LEVEL":         true,
	"LOGGER_FRP_LOGGER_LEVEL":             true,
	"CLIENT_FEATURES_ENABLE_REMOTE_SHELL": true,
	"CLIENT_FEATURES_ENABLE_FUNCTIONS":    true,
	"CLIENT_FEATURES_ENABLE_UPGRADE":      true,
}

var programNames = map[string]bool{
	"frp-panel": true, "frp-panel-client": true, "frp-panel.exe": true,
	"frpp": true, "frppc": true, "frpc": true,
}

// Tokenize splits a command string safely without invoking a shell.
func Tokenize(line string) ([]string, error) {
	var (
		tokens  []string
		cur     strings.Builder
		started bool
	)
	flush := func() {
		if started {
			tokens = append(tokens, cur.String())
			cur.Reset()
			started = false
		}
	}
	for i := 0; i < len(line); {
		c := line[i]
		switch c {
		case ' ', '\t', '\r', '\n':
			flush()
			i++
		case '#':
			if !started {
				return tokens, nil
			}
			cur.WriteByte(c)
			started = true
			i++
		case '\'':
			started = true
			i++
			for i < len(line) && line[i] != '\'' {
				cur.WriteByte(line[i])
				i++
			}
			if i >= len(line) {
				return nil, errors.New("单引号未闭合")
			}
			i++
		case '"':
			started = true
			i++
			closed := false
			for i < len(line) {
				ch := line[i]
				if ch == '\\' && i+1 < len(line) {
					next := line[i+1]
					if next == '"' || next == '\\' || next == '$' || next == '`' {
						cur.WriteByte(next)
						i += 2
						continue
					}
					if next == '\n' {
						i += 2
						continue
					}
				}
				if ch == '"' {
					closed = true
					i++
					break
				}
				cur.WriteByte(ch)
				i++
			}
			if !closed {
				return nil, errors.New("双引号未闭合")
			}
		case '\\':
			if i+1 >= len(line) {
				return nil, errors.New("命令以孤立反斜杠结尾")
			}
			if line[i+1] == '\n' {
				i += 2
				continue
			}
			if line[i+1] == '\r' && i+2 < len(line) && line[i+2] == '\n' {
				i += 3
				continue
			}
			started = true
			cur.WriteByte(line[i+1])
			i += 2
		case '|', '&', ';', '>', '<', '`':
			return nil, ErrShellSyntax
		case '$':
			if i+1 < len(line) && (line[i+1] == '(' || line[i+1] == '{') {
				return nil, ErrShellSyntax
			}
			cur.WriteByte(c)
			started = true
			i++
		default:
			started = true
			cur.WriteByte(c)
			i++
		}
	}
	flush()
	return tokens, nil
}

// ParseCommand parses a pasted frp-panel client startup command.
func ParseCommand(line string) (Result, error) {
	var res Result
	if strings.TrimSpace(line) == "" {
		return res, errors.New("请先粘贴 frp-panel 客户端启动命令")
	}
	tokens, err := Tokenize(line)
	if err != nil {
		return res, err
	}
	if len(tokens) == 0 {
		return res, errors.New("命令为空")
	}

	idx := 0
	for idx < len(tokens) && tokens[idx] == "sudo" {
		idx++
	}

	for idx < len(tokens) {
		name, val, ok := splitEnv(tokens[idx])
		if !ok {
			break
		}
		if !allowedEnv[name] {
			return res, fmt.Errorf("不支持的环境变量 %s", name)
		}
		switch name {
		case "CLIENT_ID":
			res.ClientID = val
		case "CLIENT_SECRET":
			res.Secret = val
		case "CLIENT_API_URL":
			res.APIURL = val
		case "CLIENT_RPC_URL":
			res.RPCURL = val
		default:
			res.Warnings = append(res.Warnings, fmt.Sprintf("已忽略 %s，请在界面开关中配置", name))
		}
		idx++
	}

	if idx < len(tokens) && (strings.ContainsAny(tokens[idx], `/\`) || programNames[strings.ToLower(tokens[idx])]) {
		idx++
	}
	if idx < len(tokens) {
		switch tokens[idx] {
		case "client":
			idx++
		case "master", "server":
			return res, fmt.Errorf("检测到 %s 角色命令，本应用仅管理 client", tokens[idx])
		}
	}

	var apiScheme, apiHost, rpcHost string
	var apiPort, rpcPort int
	var seenLegacy bool

	for idx < len(tokens) {
		tok := tokens[idx]
		idx++
		if tok == "" {
			continue
		}
		if !strings.HasPrefix(tok, "-") {
			return res, fmt.Errorf("无法识别的参数 %q", tok)
		}
		flagName, val, hasVal := splitFlag(tok)
		needVal := flagName != "ephemeral"
		if needVal && !hasVal {
			if idx >= len(tokens) {
				return res, fmt.Errorf("参数 %s 缺少取值", tok)
			}
			val = tokens[idx]
			idx++
		}
		switch flagName {
		case "s", "secret":
			res.Secret = val
		case "i", "id":
			res.ClientID = val
		case "api-url":
			res.APIURL = val
		case "rpc-url":
			res.RPCURL = val
		case "j", "join-token":
			return res, errors.New("暂不支持 join-token，请复制包含 -i 和 -s 的客户端启动命令")
		case "ephemeral":
			res.Warnings = append(res.Warnings, "已忽略 --ephemeral")
		case "r", "rpc-host":
			rpcHost, seenLegacy = val, true
		case "t", "api-host":
			apiHost, seenLegacy = val, true
		case "c", "rpc-port":
			n, err := strconv.Atoi(val)
			if err != nil {
				return res, fmt.Errorf("--rpc-port 不是有效数字: %s", val)
			}
			rpcPort, seenLegacy = n, true
		case "p", "api-port":
			n, err := strconv.Atoi(val)
			if err != nil {
				return res, fmt.Errorf("--api-port 不是有效数字: %s", val)
			}
			apiPort, seenLegacy = n, true
		case "e", "api-scheme":
			apiScheme, seenLegacy = val, true
		default:
			res.Warnings = append(res.Warnings, fmt.Sprintf("已忽略未识别参数 %s", tok))
		}
	}

	if seenLegacy {
		if res.APIURL == "" && apiHost != "" {
			if apiScheme == "" {
				apiScheme = "http"
			}
			if apiPort == 0 {
				apiPort = 9000
			}
			res.APIURL = fmt.Sprintf("%s://%s:%d", apiScheme, apiHost, apiPort)
			res.Warnings = append(res.Warnings, "API URL 由旧版参数推导，请核对协议和端口")
		}
		if res.RPCURL == "" && rpcHost != "" {
			if rpcPort == 0 {
				rpcPort = 9001
			}
			res.RPCURL = fmt.Sprintf("grpc://%s:%d", rpcHost, rpcPort)
			res.Warnings = append(res.Warnings, "RPC URL 由旧版参数推导，如走 HTTPS 反代请改为 wss://")
		}
	}

	if res.ClientID == "" {
		res.Missing = append(res.Missing, "客户端 ID")
	}
	if res.Secret == "" {
		res.Missing = append(res.Missing, "客户端密钥")
	}
	if res.APIURL == "" {
		res.Missing = append(res.Missing, "API URL")
	}
	if res.RPCURL == "" {
		res.Missing = append(res.Missing, "RPC URL")
	}
	res.SecretDetected = res.Secret != ""
	res.SecretLength = len([]rune(res.Secret))
	return res, nil
}

func splitEnv(tok string) (string, string, bool) {
	eq := strings.IndexByte(tok, '=')
	if eq <= 0 {
		return "", "", false
	}
	name := tok[:eq]
	for i, r := range name {
		if r == '_' || (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9' && i > 0) {
			continue
		}
		return "", "", false
	}
	return name, tok[eq+1:], true
}

func splitFlag(tok string) (name, val string, hasVal bool) {
	if strings.HasPrefix(tok, "--") {
		body := tok[2:]
		if eq := strings.IndexByte(body, '='); eq >= 0 {
			return body[:eq], body[eq+1:], true
		}
		return body, "", false
	}
	body := tok[1:]
	if len(body) <= 1 {
		return body, "", false
	}
	if body[1] == '=' {
		return body[:1], body[2:], true
	}
	return body[:1], body[1:], true
}
