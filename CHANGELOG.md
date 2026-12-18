# 变更更新（CHANGELOG）

> 本文件是公开仓库文档面（README.md + 本文）中的变更记录，按时间倒序。
> 记录只含「可公开」信息：里程碑、结构变化、公开契约面变化；内部工作细节在本地。

## 2026-12-19 —— P1 Go 工程骨架

- 引入 `go.mod`：Go 1.27，module `github.com/xincen0725/token-freedom`，零第三方依赖。
- 工程结构：`cmd/apihub/main.go`（入口，默认端口 8890）、`internal/httpd/`（stdlib 方法路由 + `x-request-id`）、`internal/protocol/`（SSE 帧渲染）、`internal/modelcatalog/`（静态目录回放）、`config.example.toml`（示例配置）。
- 已实现端点：`GET /health`（骨架原子集：`status/version/db/mock_upstream` 等）、`GET /v1/models`（静态目录回放，无目录时回空列表）。调试端点 `GET /debug/echo`（SSE echo，非公开契约面，生产关闭）。
- 文档入库边界收紧：公开仓库文档面仅为 `README.md` + 本文件；内部工作文档全部本地保存。
- CI：`.github/workflows/contract-guard.yml` 漂移门禁（契约快照 + gofmt/go vet）。

## 2026-12-19 —— P0 接口契约冻结

- 完成公开协议面的机制快照：`tools/p0/contract/`（接口清单 + 冻结快照 + 校验脚本）。
- 漂移门禁进入 CI（`contract-guard` workflow）。
- 工具链自检脚本 `tools/p0/ensure-tools.py`。
- 变更原则：接口冻结面只增不删；变更走本地决策日志并同步快照。

## 2026-12-18 —— 仓库初始化与治理

- 仓库创建：README（法律边界）、LICENSE（PolyForm Noncommercial 1.0.0）、.gitignore（敏感数据/凭证/反向字节/golden fixtures 除外）。
- 公开仓库边界：只承载代码、文档与构建脚本；任何运行时数据、账号、密钥不入库。
- 方向：Go 重写核心网关 / 调度 / CLI / API，模块化渐进，旧网关不停机。