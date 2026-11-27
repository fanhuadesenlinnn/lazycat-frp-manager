package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/fanhuadesenlinnn/lazycat-frp-manager/internal/config"
	"github.com/fanhuadesenlinnn/lazycat-frp-manager/internal/web"
)

var version = "1.0.0-dev"

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "启动失败："+err.Error())
		os.Exit(1)
	}
}

func run() error {
	fs := flag.NewFlagSet("lzc-frp-manager", flag.ExitOnError)
	var (
		listenAddr   = fs.String("listen", envOr("LZCFRP_LISTEN", "127.0.0.1:18080"), "管理界面监听地址")
		unixSocket   = fs.String("unix-socket", "", "仅通过私有 Unix Socket 提供后台接口")
		proxySocket  = fs.String("proxy-socket", "", "网关模式：反向代理到后台 Unix Socket")
		dataDir      = fs.String("data-dir", envOr("LZCFRP_DATA_DIR", defaultDataDir()), "持久化数据目录")
		clientBin    = fs.String("client-bin", "", "frp-panel-client 可执行文件路径")
		requireAdmin = fs.Bool("require-admin", envBool("LZCFRP_REQUIRE_ADMIN", true), "要求懒猫管理员角色")
		trustIngress = fs.Bool("trust-ingress", envBool("LZCFRP_TRUST_INGRESS", false), "信任懒猫 Ingress 身份头")
		noAuth       = fs.Bool("insecure-no-auth", false, "仅本机回环调试用：关闭鉴权")
		showVersion  = fs.Bool("version", false, "打印版本号")
	)
	if err := fs.Parse(os.Args[1:]); err != nil {
		return err
	}
	if *showVersion {
		fmt.Printf("lzc-frp-manager %s (%s/%s)\n", version, runtime.GOOS, runtime.GOARCH)
		return nil
	}
	if *proxySocket != "" {
		return runGateway(*listenAddr, *proxySocket)
	}

	store, err := config.Open(*dataDir)
	if err != nil {
		return err
	}
	binPath := resolveClientBin(*clientBin)
	srv, err := web.New(store, web.Options{
		Version:      version,
		ClientBinary: binPath,
		StartedAt:    time.Now(),
		RequireAdmin: *requireAdmin,
		TrustIngress: *trustIngress,
		DisableAuth:  *noAuth,
		LogCapacity:  1000,
	})
	if err != nil {
		return err
	}

	var ln net.Listener
	endpoint := *listenAddr
	if *unixSocket != "" {
		if err := os.MkdirAll(filepath.Dir(*unixSocket), 0o700); err != nil {
			return err
		}
		_ = os.Remove(*unixSocket)
		ln, err = net.Listen("unix", *unixSocket)
		if err != nil {
			return err
		}
		_ = os.Chmod(*unixSocket, 0o600)
		endpoint = "unix:" + *unixSocket
	} else {
		ln, err = net.Listen("tcp", *listenAddr)
		if err != nil {
			return err
		}
	}

	httpSrv := &http.Server{
		Handler:           srv,
		ReadHeaderTimeout: 10 * time.Second,
	}

	srv.StartAutoConnections()
	fmt.Printf("lzc-frp-manager %s listening on %s (client_bin=%q)\n", version, endpoint, binPath)

	errCh := make(chan error, 1)
	go func() {
		if err := httpSrv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)

	select {
	case err := <-errCh:
		return err
	case <-sigCh:
		ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(ctx)
		srv.Close(ctx)
		if *unixSocket != "" {
			_ = os.Remove(*unixSocket)
		}
		return nil
	}
}

func runGateway(listenAddr, sockPath string) error {
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", sockPath)
		},
		ResponseHeaderTimeout: 30 * time.Second,
	}
	target, _ := url.Parse("http://unix")
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.Transport = transport
	proxy.FlushInterval = 100 * time.Millisecond

	ln, err := net.Listen("tcp", listenAddr)
	if err != nil {
		return err
	}
	srv := &http.Server{
		Handler:           proxy,
		ReadHeaderTimeout: 10 * time.Second,
	}
	fmt.Printf("lzc-frp-manager gateway listening on %s -> unix:%s\n", listenAddr, sockPath)

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		<-sigCh
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	}()

	if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func resolveClientBin(explicit string) string {
	if explicit != "" {
		if st, err := os.Stat(explicit); err == nil && !st.IsDir() {
			abs, _ := filepath.Abs(explicit)
			return abs
		}
	}
	exe, err := os.Executable()
	if err == nil {
		dir := filepath.Dir(exe)
		for _, name := range []string{"frp-panel-client", "frp-panel"} {
			cand := filepath.Join(dir, name)
			if st, err := os.Stat(cand); err == nil && !st.IsDir() {
				return cand
			}
		}
	}
	for _, name := range []string{"frp-panel-client", "frp-panel"} {
		if found, err := exec.LookPath(name); err == nil {
			return found
		}
	}
	return ""
}

func defaultDataDir() string {
	if _, err := os.Stat("/lzcapp/var"); err == nil {
		return "/lzcapp/var/frp-manager"
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".lazycat-frp-manager")
}

func envOr(k, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(k)); v != "" {
		return v
	}
	return fallback
}

func envBool(k string, fallback bool) bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv(k)))
	if v == "" {
		return fallback
	}
	return v == "1" || v == "true" || v == "yes"
}
