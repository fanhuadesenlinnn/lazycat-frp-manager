# FRP 客户端管家（LazyCat Microserver）

新一代面向懒猫微服的 `frp-panel` 客户端管理应用（应用 ID：`cc.linkzen.frpmanager`），使用纯 Go 标准库 + 零依赖现代前端重新实现。

## 相比旧版的核心改进

1. **主动健康看门狗（Active Watchdog）**：不再只等子进程崩溃；持续监控 `frpp-runtime.json`，一旦进程存活但 RPC 未注册、心跳超时（>25s）或隧道全断持续超过阈值（默认 45s），自动记录原因并优雅重建进程组，彻底解决“进程还活着但隧道假死断开”的问题。
2. **SSE 零轮询实时推送**：状态与日志均通过 Server-Sent Events 增量流式推送，替代旧版高频全量轮询，低 CPU 占用、毫秒级响应。
3. **双端一键诊断**：页面内置本地端口（TCP）+ 公网入口（HTTP/HTTPS）并发探测，1 秒区分本地服务故障、FRP 断连或公网 502。
4. **现代高质感 UI**：左侧连接导航 + 顶部 KPI 概览 + 隧道状态卡 + 可过滤/复制的实时终端日志 + 抽屉式命令智能解析导入，原生自适应浅色/深色主题。
5. **安全边界**：应用容器（gateway）与 Host 网络后台（backend）通过私有 Unix Socket 通信，不暴露宿主机 TCP 端口；客户端密钥走环境变量不进进程参数、日志自动脱敏；默认关闭远程终端与 Serverless 函数。

## 本地开发与测试

```sh
go test -v ./...
go run . --listen 127.0.0.1:18080 --data-dir /tmp/frp-mgr-dev --insecure-no-auth
```

## 交叉编译（linux/amd64 & linux/arm64）

```sh
chmod +x scripts/build-binaries.sh content/start.sh
./scripts/build-binaries.sh
```
