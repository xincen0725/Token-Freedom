# 变更更新（CHANGELOG）

> 本文件是公开仓库文档面（README.md + 本文）中的变更记录，按时间倒序。
> 记录只含「可公开」信息：里程碑、结构变化、公开契约面变化；内部工作细节在本地。

## 2027-01-02 —— P8 第七十九片：控制台出口槽保存与删除

- 新增两条仅回环控制台路由（旧版 `console_egress_slot_save` / `console_egress_slot_delete`
  逐字翻译）：
  - `POST /api/console/egress/slots`：创建或替换运行时出口槽。`config.toml` 的槽拒绝
    修改；部分保存保留未携带字段（`keep_proxy` 保留已存代理地址，缺省的 label /
    local_address / parent / enabled 沿用旧值，缺省与 null 的 subscription 沿用已记录
    的订阅行）；新的或变更的订阅立即展开为 `<id>#n` 子槽并返回展开报告；纯停用不触发
    重新展开，重新启用或启用状态的常规保存会重新展开；显式空订阅清空记录行。成功后
    把运行时槽（含展开出的子节点）整份原子写入 `<state_dir>/egress_slots.json`，
    写失败返回 500「槽位已生效但写入失败：…」。响应含 `slot`、`egress` 表、
    `expanded`、`converter`/`converter_slot`/`parked`（当前进程无出口转换桥，恒为空/
    false）。
  - `DELETE /api/console/egress/slots/{slot_id}`：删除运行时槽（容器连同其子槽一起
    消失）并重写槽存储；未知 id 404「出口槽 '<id>' 不存在」、配置槽 400 拒绝；
    响应 `{ok, egress}`。
- 出口池与槽存储按服务器实例懒构建并常驻（对齐旧版 `app.state.egress`），保证展开
  出的子槽在进程内保留父容器关系、容器删除可级联；修复重复展开时已存在子槽在注册
  顺序中重复追加的问题。
- 新增 4 项路由测试；59 包全绿、三包 `-race` 绿、契约 sanity 78/81 且 snapshot in
  sync；契约未实现路由 43 → 41 条。

## 2027-01-02 —— P8 第七十八片：出口订阅下载、节点展开与出口探测核心

- 订阅下载（旧版 `providers/subscription.py` 的 `fetch` 逐字翻译）：带 Clash 风格
  User-Agent 与 `Accept: */*` 下载订阅、剥离 `sub:` 强制前缀、忽略宿主环境代理并跟随
  重定向；网络失败或状态码 ≥400 统一报告「下载失败：…」/「下载失败：HTTP <code>」，
  成功交给既有解析器（base64/Clash YAML/分享链接）。
- 出口节点展开（旧版 `EgressPool.expand_subscriptions` 逐字翻译）：对每个订阅容器
  的每一行（可下载 URL 或内联代理/分享链接）解析出可拨号节点并注册为 `<id>#1…`
  运行时子槽，记录跳过的需转换节点与逐行错误；重新展开先清掉旧子节点（账号绑定的
  节点消失后会明确报错而非拨旧节点），但保留节点级改名与停用状态；可只展开指定容器。
- 出口探测（旧版 `EgressPool.probe` 逐字翻译）：经已解析出口（直连、内联或注册的
  HTTP 代理、指定本地源地址）访问回显服务，从纯文本/JSON/中文句子中提取出口 IP 并
  报告毫秒延迟；解析失败（未知槽、已停用、订阅容器）、HTTP 状态 ≥400、超时与连接失败
  均以 `ok:false` 结构返回而不抛出。
- 新增 4 项测试（订阅下载 1、展开 2、探测 1），59 包全绿、`egress`/`subscription`
  两包 `-race` 绿、契约 sanity 不变（本片为第 79 片控制台出口三路由的核心铺垫，
  未新增路由，未实现仍 43 条）。

## 2027-01-02 —— P8 第七十七片：控制台记忆三端点

- 新增仅回环控制台路由（旧版 `console_memory_state/archive/write` 逐字翻译）：
  - `GET /api/console/memory?platform=`：返回展示路径与磁盘解析路径、各文件是否存在与
    是否超限、每个有文件式记忆的客户端一行（WorkBuddy / ZCode / Qoder 的标签、证据
    依据、是否按日、可写目标文件、存储格式、目标字节数、路径、存在性、超限标记）、
    当前平台客户端文件的网关记忆块与整个文件字节数、回落目录及其解析路径、归档阈值
    20000、七个无记忆平台的中文原因、以及记忆提示总开关状态。
  - `POST /api/console/memory/archive`：把超过阈值的档案原样归档为带时间戳副本并重建
    `INDEX.md`；未超阈值返回 `ok:false` 与原因，文件不存在 404，目标只能是 `system`
    或 `project`（当天日志不归档）。
  - `POST /api/console/memory/write`：默认追加（已有网关段落则合并为一段），
    `replace` 显式整段替换；Markdown 只改网关自有段落、CLI profile 信封整份重写并保留
    `.bak` 备份；写入前定位到具体客户端文件，找不到返回带客户端名称的 404。
- 运行时设置新增 `MemoryConsole()` 访问器；记忆包导出 `Layouts()` 表序视图；新增 3 项
  路由测试，59 包全绿、三包 `-race` 绿、契约 sanity 78/81 且 snapshot in sync；契约
  未实现路由 46 → 43 条。

## 2027-01-01 —— P8 第七十六片：记忆文件写回与归档层

- 记忆模块补齐文件层（旧版 `core/memory.py` 写回/归档部分逐字翻译）：按平台定位
  客户端正在读取的记忆文件（WorkBuddy 取解析后的 home 下 `user-<uid>-personal/MEMORY.md`，
  无 uid 取最近修改者；找不到客户端文件时回落 CLI 存储 `~/.workbuddy-ai/memory/<uid>_memory.md`；
  ZCode/Qoder 取用户级 `AGENTS.md`），并以该文件的格式（Markdown 段落 / CLI profile 信封）
  读取或写回。
- 写回语义：Markdown 文件只替换或追加网关自有的「## 记忆（网关维护）」段落，其余字节原样
  保留；CLI profile 信封整份重写（`## Memory Block` 与 `RAW_JSON` 尾同步，不转义 HTML/中文）；
  写入前先备份为 `.bak`，缺失文件拒绝创建，保留 LF 换行与文件权限。
- 归档语义：超过 20000 字符的档案原样复制为 `<名称>.<YYYYMMDD-HHMMSS>.archive.md` 并重建
  `INDEX.md`（按名排序列出每个归档的字节数）；原件与字节不变。
- 记忆布局补充 `storage`/`basis` 元数据与无记忆平台的原因文案表；新增 5 项测试（含
  10.9KB 旧版实跑黄金夹具覆盖路径/目标/读取/写入/归档/常量），59 包全绿、`memory` 包
  `-race` 绿、契约 sanity 不变（本片不新增路由，未实现仍 46 条）。

## 2027-01-01 —— P8 第七十五片：`GET /api/console/usage` 用量统计与剩余额度

- 新增用量统计聚合（旧版 `console/usage_stats.py` 逐字翻译）：一次遍历账本行
  产出卡片总额（请求/完成/失败/上游中止分离计数、token 分类、积分、成功率、
  平均延迟/TTFT/速度/缓存命中率）、按小时或按天的时间序列、按模型与按账号
  明细、积分流水（含 0 积分免费档并标记 `free`）、365 天日历热力图与五组
  分位数；`range` 支持 `today`/`3d`/`week`/`month`/`30d`/`all`（未知回落
  `today`，周从周一起、月从 1 日起，均按北京时间零点）。
- 新增剩余额度估算（旧版 `console/quota_stats.py` 逐字翻译）：按模型给出推断
  预算与来源（已知固定值 / 撞线实测均值 / 24 小时消费×2 估算）、每账号窗口内
  消费与剩余（窗口锚定账号自己的重置时刻；`kimi-k3.2-flash` 为 5 小时窗口）、
  停用/吊销/冷却账号标记为不可用且不计入总量、删除的账号立即从面板消失、仅
  展示白名单免费模型、按平台过滤账本行。
- 新增路由 `GET /api/console/usage`（仅回环）：读取 `<state_dir>/usage/usage.jsonl`
  并内联 `quota` 块，工作台 pool 的在线账号经注册表按需只读装载。
- 59 包全绿（新增 2 包）、四包 `-race` 绿、契约 sanity 78/81 且 snapshot in
  sync、新增 11 项测试（含 50KB 用量黄金夹具与 16KB 额度黄金夹具对旧版实跑
  输出的逐字段对照）；契约未实现路由 47 → 46 条。

## 2027-01-01 —— P8 第七十四片：Tavily 控制台密钥池与官方用量面板

- 新增 Tavily 官方用量读取（旧版 `providers/tavily_usage.py` 逐字翻译）：
  `GET https://api.tavily.com/usage` 携带 Bearer key，逐 key 并发读取、顺序
  与 key 文件一致；数字字段保留 null 与 0 的区别，剩余额度 = max(0, limit −
  usage)；401 标注「401 无效或已撤销」、其它状态 `HTTP <code>`、非 JSON/结构
  不符分别给出中文原因，网络失败只记 `网络失败：<类名>` 不抛出。
- 新增控制台路由（loopback-only）：
  - `GET /api/console/tavily`：官方读数与本地计数并排，不归一化；官方读不到
    remaining 时回落本地估算并标注来源，列出已删除 key 的本地遗留（orphaned），
    汇总 healthy / total_remaining / plan；备注随行返回。
  - `POST /api/console/tavily/keys`：先经官方接口验签再加入池子；重复 409、
    验签失败 400 并带原因、空 key 400、坏请求体 400；成功后整份原子重写 key
    文件（去空去重保序、保留在池 key 的备注），并刷新进程级密钥池。
  - `DELETE /api/console/tavily/keys?masked=`：按掩码名删除，未知 404、缺参
    400，剩余备注保留。
  - `POST /api/console/tavily/notes`（旧版既有、非契约清单）：按掩码名设置或
    清除备注（去空白、最多 120 字符），未知 404。
- 57 包全绿、`tavily`/`httpd` 两包 `-race` 绿、契约 sanity 78/81 且 snapshot
  in sync、新增 8 项测试；契约未实现路由 50 → 47 条。

## 2027-01-01 —— P8 第七十三片：根页、密钥池、日志、设置与限额六条控制台路由

- 新增运行时 API 密钥存储（旧版 `api/keys.py` 逐字翻译）：`hub-` 前缀 +
  `secrets.token_urlsafe(24)`（36 字符）、创建时返回一次明文、后续只出
  掩码（前 8 + `…` + 后 4）、`enabled` 过滤、常量时间比对、JSON 持久化
  到 `api_keys.json`（位于状态目录；未配置时回退旧版 `data/`）；控制台
  `POST /api/console/keys`（`label` 去空白，空值为「未命名」）与
  `DELETE /api/console/keys/{key_id}`（404「密钥不存在」，未初始化 503）。
- 鉴权链接入运行时密钥：`authorize` 按旧版 `require_api_key` 顺序先校验配置
  密钥、最后匹配控制台密钥；`keyIDFor` 修正为提取 bearer token 后返回配置
  密钥的 `cfg-<sha256前8位>` 或控制台密钥的稳定 id，注入块范围选择器与请求
  注入同步列出控制台密钥。
- 新增控制台日志环形缓冲（旧版 `logging.py` 逐字翻译）：容量 500、丢弃
  INFO 及以下的 `uvicorn.access`/`httpx`/`httpcore` 噪声（WARNING 以上保留）、
  北京时间 `HH:MM:SS`、`recent_logs` 精确 level/limit 切片规则（`limit<=0`
  仍取最后一条、按整环长度截断）；`GET /api/console/logs`（`limit` 非法整数
  返回 422）；主进程把标准日志接到环形缓冲并跳过访问日志噪声。
- 新增 `GET /api/console/settings`：一次返回 server（默认 127.0.0.1:8800 /
  INFO / mock_upstream / 120s）、security（require_api_key 默认开启、
  allowed_ips 默认 loopback、配置密钥数）、keys（仅掩码）、runtime（运行时
  设置完整视图）、account_limits（限额表）、providers（含关闭的平台；models
  去掉 `*` 与 kiro 不可路由的 `auto`；balance_unit 读取守卫额度单位缓存；
  platform_enabled 读取运行时平台开关；enabled/origin 独立）。
- 新增 `POST /api/console/settings/limits`：按旧版 `AccountLimits.update` 的
  Python 强转规则解析 `{limits:{key:{global,platforms}},credits_refresh_hours}`
  （非法/负数归 0、空白/null 覆盖项删除继承、未知键与非对象补丁忽略、刷新
  小时夹到 0..168 且坏值保留当前值），并与注册表/账号池共享同一限额实例；
  `limits` 非对象返回 400「limits 必须是对象」。
- 新增 `GET /` 根页（`{"name":"apihub","version":"0.1.0","docs":"/docs"}`，
  使用精确 `GET /{$}` 模式避免吞掉未知路径）。
- 新增 23 项测试（密钥存储 7、日志环 8、限额解析/额度单位 2、控制台端点 6），
  57 包全绿、四包 `-race` 绿、契约快照不变（sanity 78/81，snapshot in sync）。

## 2026-12-31 —— P8 第七十二片：账号管理端点（启停/改名/备用/出口/移入回收站/刷新/重载）

- 新增共享账号文件操作包（旧版 `providers/account_admin.py`）：路径必须在
  账号池目录内（越界报错）、文件名安全 stem（去特殊字符、压缩连续点号、
  上限 96 字）、JSON 原子写入（`.admin.tmp` 临时文件改名）、回收站目录与
  重名避让。
- 逐字翻译 `workbuddy_native` 的七个账号管理方法（启停、改名、按账号备用
  积分覆盖、出口槽绑定/直连解绑、移入回收站/只读迁移目录墓碑隐藏、单号
  刷新令牌续期、重载账号目录），在控制台注册对应的七个契约内路由：
  `enabled`、`label`、`reserve`、`egress`、`trash`、`refresh`、`reload`。
- 启停、改名、备用积分和出口绑定只写网关自己的 `state.json`（同旧版设计），
  不改写凭据文件；回收站优先定位网关自己的账号目录：外部只读迁移目录里的
  账号只打 `removed_at` 墓碑隐藏（文件原封不动），网关自己的文件才移动到
  `<数据根>/trash/<时间戳>/`（绝不物理删除）。
- 补充状态读写 `MarkRemoved`/`UnmarkRemoved`/`RemovedUids`/
  `SetAutoDisabled`/`ClearAutoDisabled`/`ClearAccountState`，并让账号加载器
  过滤带墓碑的 uid；`SetLabel` 的 120 字上限改为按 Unicode 字符截断，避免
  中文被字节截断切坏。
- 56 包全绿、四包 `-race` 绿、新增 2 项测试（全部在临时隔离账号目录运行）。

## 2026-12-31 —— P8 第七十一片：运营提示块商店与四个控制台注入端点

- 逐字翻译旧版 `core/inject.py` 与 `api/injection_store.py`：四个槽位
  （`prefix` 客户端提示词之前 / `suffix` 之后 / `before_user` 首条用户消息之前
  / `after_user` 之后），`Block`（含标题/正文/槽位/启用/平台范围/密钥范围，
  按平台和 `api_key_id` 判断适用范围，空范围=全部）、`coerce_blocks`（接受
  列表或 `{"blocks":[...]}`，非法或重复 id 换新 id、槽位非法回退 `prefix`、
  正文上限 16 KiB、标题上限 120 字、上限 32 块）、五个示例块原文、`merge`
  （幂等，前缀块在前、后缀块在客户端系统文本之后）、`wrap_first_user`
  （用 `<system-reminder>` 包住首条用户消息、幂等、不凭空造 user 消息）、
  `render`/`preview`/`to_payload`；`Store` 持久化到 JSON（version=1，原子
  写入），提供 `Blocks/ForRequest/Replace/Upsert/Delete/ToDict/Reload`。
- 请求转发前合并运营块与内置记忆块（一个入口一次性处理 prefix/suffix 与
  before_user/after_user，幂等；外部线路密钥范围块在没有匹配 key id 时不注入；
  key id 取当前请求的 `ApiKeyPolicy.scope_id` 规则 `cfg-<sha256前8位>`）。
- 控制台新增契约内四个端点：`GET /api/console/injection`（blocks/examples/
  slots/limits/choices）、`POST /api/console/injection/preview`（按当前输入
  预览合并结果）、`POST /api/console/injection/save`（全量替换保存）、`POST
  /api/console/injection/delete?block_id=...`（按 id 删除）。
- 顺手对齐旧版运行时设置更新细节：`context_compress_mode` 非法值保留当前值、
  `daily_activity_hour` 坏值/≤0 回退 9、`POST /api/console/settings/runtime`
  查询参数按 FastAPI 声明类型解析（bool/int 非法字符串返回 422）。
- 55 包全绿、四包 `-race` 绿、新增 6 项测试。

## 2026-12-31 —— P8 第七十片：agentic 搜索、SSE 清洗与 /v1/tools 两个工具端点

- 补齐旧版 `core/search.py` 的 SSE 与清洗函数：`find_frame_separator`、
  `parse_sse_frame`、`sse_frames`（结尾无空行的 done 帧也会产出）、
  `clean_synthesis`（剥 `<selected-refs>` 标签正文，非字符串返回空串）、
  `extract_sources`（Markdown 链接在前、裸链接去重、20 条上限与标点清理）。
  已用旧版 Python 运行输出逐字比对锁定结果。
- 逐字翻译旧版 `providers/agentic_search.py`：读取启用的未过期账号文件、
  POST `/agenttool/v1/agentic_search`（stream=true、`biz_via` 按 realm、
  `search_mode` 环境默认 2、超时默认 120 上限 300）、401/429 换下一个账号
  （最多 2 个），非重试错误立即停；只收 `event: done` 帧的 `synthesis.content`，
  清洗后提取来源映射为搜索响应（第一个来源带正文，无来源时合成兜底条目）。
- 搜索结果 JSON 字段与旧版 Pydantic 模型逐字对齐：可选字段缺省时输出
  `null`（含 `next_start_index`、`query`、`errors: []`），不再因 `omitempty`
  省略字段。
- 契约内两个公开工具端点接通：`POST /v1/tools/agentic_search` 与
  `POST /v1/tools/tavily_search`（API Key 鉴权、`query` 必填 400、`max_results`
  上限 20、显式 `api_key` 直传；重试类搜索错误 502 `search_upstream_failed`、
  非重试类 400 `search_failed`）。
- 54 包全绿、四包 `-race` 绿、新增 8 项测试。

## 2026-12-31 —— P8 第六十九片：每日活跃循环、控制台活跃历史与账号测试

- 逐字翻译旧版 `workbuddy_native` 的每日活跃调度与手动方法：
  `_activity_loop`（启动不立即跑，睡到下一个本地 `ACTIVITY_HOUR=1:00`，
  单次 tick 异常只记录不终止循环）、`_seconds_until`（至少 60 秒）、
  `_activity_tick`（开关关/平台关跳过，本地小时早于 1 跳过，只跑就绪的国际版
  账号，按活动日去重，单号异常记入日志不影响其余账号，成功写活动日并记日志）、
  `_log_activity`（统一记录文本模板，manual/scheduled 触发标记）、
  `daily_activity(uid="")`（手动按 uid 或昵称找账号，或全部国际版账号；成功
  写 `活跃 x/y`，不污染定时活动日，历史记 `trigger=manual`）。
- 控制台补齐两个契约内端点（契约快照本来就登记）：`GET
  /api/console/accounts/{provider_id}/activity`（`range/account/task/result/limit`
  过滤，返回 `rows/count/total/provider_id`）与 `POST
  /api/console/accounts/{provider_id}/test`（`account_id` 必填 400、未知提供方
  404、sidecar 提供方 400 只读提示；workbuddy 发送 ping 流式测试，模型取请求体
  或运行时设置 `workbuddy_test_model`，应答附 `provider_cooling`）。
- 运行时设置 `daily_activity_enabled`、`daily_activity_model`、
  `workbuddy_test_model` 已有真实消费端；`daily_activity_hour` 与旧版保持一致
  （旧版 `ACTIVITY_HOUR` 为常量未接该设置），`memory_project_root` 仍为旧版的
  控制台侧字段（仅控制台存在性检查用）。
- 每日活跃循环同时接入直连启动入口（`cmd/apihub/main.go` 为每个
  `workbuddy-native` 调 `StartWorkbuddyActivity`，幂等、退出时取消）。
- 53 包全绿、相关包 `-race` 绿、新增 8 项测试。

## 2026-12-31 —— P8 第六十八片：WorkBuddy 国际版网页活跃（ACP 回合 + 活动流程）

- 逐字翻译旧版 `providers/workbuddy_webagent.py`：ACP 通道以流式 HTTP
  承载（GET 开 SSE 拿 `Acp-Connection-Id`，POST 发 JSON-RPC），`initialize`
  → `session/load` → 可选 `session/set_model` → `session/prompt`，统计
  `session/update` 事件与 `agent_message_chunk` 段数；沙箱冷启动 404/连接
  失败按 8 次、3 秒间隔重试；轮询会话状态，`completed` 结束、`failed/error`
  带原因结束、其余超时报「会话在 Ns 内没有跑完」。
- 逐字翻译旧版 `providers/workbuddy_activity.py`：浏览器身份请求头、
  建会话（`conversationOrigin`/插件、10105 与「上限」识别为 live 会话满额）、
  读会话沙箱 link/token、查会话状态、`stop`/`delete` 释放会话、`daily_activity`
  全流程（建会话 → 读沙箱 → 跑一轮 → 成功后仅 stop 保留会话、失败 stop+delete；
  默认提示 `Hi`、默认免费模型 `deepseek-v4.1-flash`）。
- 53 包全绿、新增 4 项测试。

## 2026-12-31 —— P8 第六十七片：搜索后端与自动预检索接线

- 新增 Tavily 搜索后端（旧版 `providers/tavily_search.py`）：密钥文件/环境变量
  读取与去重、按 UTC 月持久化的「最少使用优先」密钥池（额度按搜索深度计费，
  401 停用密钥、432/433/434 停用到下月、429 限流、响应 `usage.credits` 回填
  真实扣费、失败退款、掩码快照）、POST 搜索请求体与状态码映射、结果清洗
  （空 URL 丢弃、规范化 URL 去重保留 query string、同站点最多 2 条、内容按
  字符数上限截断并标记、标题缺失回退 URL）。
- 新增网关侧自动预检索（旧版 `core/search_prefetch.py`）：只在最后一条用户
  消息上按措辞判断（时效词触发、元问题优先抑制、过短不搜）；剥离客户端注入
  的 `<system-reminder>` 嵌套块、`<user_query>` 标签优先、残余标记清除；命中
  后截断超长查询、调用搜索后端并把带检索词与来源链接的结果块追加为一条新的
  用户消息（不进入系统提示，保持前缀缓存）；搜索失败或零命中不改动请求。
- 运行时设置 `search_prefetch_enabled` 开启后，预检索在图片裁剪、记忆提示、
  行为规则、循环守卫之前执行，覆盖三个直连出口；可选注入自定义搜索函数。
- 53 包全绿、五包 `-race` 绿、新增 33 项测试。

## 2026-12-31 —— P8 第六十六片：工具输出归档与语义压缩

- 新增工具输出归档（旧版 `providers/tool_archive.py`）：当一条请求里工具
  结果总字符数超过 256 KiB 时，从最新往前数、除最近 5 条与出错结果外，把
  不少于 2000 字的结果按内容寻址（SHA-256 前 16 位）写入
  `<状态目录>/tool_archive/<日期>/`，原位置换成含绝对路径、原大小、首行
  预览与「只读一次」提示的回执；已是归档文件读取结果的、以及出错回执不归档；
  旧于 7 天的日期目录在写入后清理。
- 新增工具输出语义压缩（旧版 `providers/tool_output.py`）：对 `ls -l`、
  按文件分组的 `grep` 命中、长路径清单按形状压缩并给出摘要；出错回执、
  过小（<800 字）与过大（>200000 字）结果不压缩；压缩结果为空或更长则
  放弃；`Stdout:`/`Stderr:`/`Exit Code:` 等执行器回执外壳与工具循环守卫
  追加的提示原样保留。
- 两个开关（`tool_output_archive_enabled`、`tool_output_compress_enabled`，
  默认均开）在请求转发前、工具循环守卫之后按「先归档再压缩」执行一次，覆盖
  三个直连出口与所有提供者；开关关闭、未配置状态目录（仅归档不落盘）或未
  初始化设置时相应行为不生效，不修改入参请求。
- 50 包全绿、五包 `-race` 绿、新增 21 项测试。

## 2026-12-31 —— P8 第六十五片：记忆维护提示注入

- 新增记忆维护提示包（旧版 `core/memory.py` 的提示相关子集）：为 WorkBuddy、
  ZCode、Qoder 三个有文件记忆的客户端各自解析路径（系统级档案、当天记忆、
  项目记忆，均为面向模型的相对/`~` 路径，POSIX 分隔符；WorkBuddy 按账号目录
  并探测国内/国际配置根），渲染带路径、触发条件、归档规则与「系统级只读」
  约束的记忆维护说明；另提供不点名任何目录的中性说明。
- 运行时设置 `memory_prompt_enabled` 开启后，按 `memory_prompt_platforms`
  （空 = 全部有记忆的平台，也可精确选择）把对应平台的说明追加到系统提示词
  末尾；`memory_system_file` 可覆盖系统级档案路径。外接（侧车）线路客户端
  未知，只追加中性说明；没有文件记忆的平台不追加；已有同一说明不重复追加，
  多条 system 行合并为唯一一条置顶。关闭、未初始化设置或平台不在范围内时
  请求保持原样。
- 48 包全绿、四包 `-race` 绿、新增 18 项测试（含与旧版逐字一致的 SHA-256
  文本对照）。

## 2026-12-31 —— P8 第六十四片：代理行为规则注入

- 新增平台中立的代理行为规则包（旧版 `providers/prompt_rules.py` +
  `core/agent_rules.py`，规则资产 `agent_rules.json` 原样内嵌）：4 个类别
  30 条规则，按「标题 + 每条一行 `- ` 要点」渲染；加载时校验类别/规则
  必填字段、重复 id 与规则指向未知类别。
- 按 `agent_rules_enabled`（默认关）与 `agent_rules_platforms`（空列表 =
  全部平台，忽略空项、精确匹配平台名）决定是否注入：规则放在已有系统文本
  之前合并为唯一一条 system 消息（不新增第二条 system 行，保留其余消息的
  顺序、工具调用与工具结果配对）；空规则文本不动请求，重复调用不堆叠。
- 在路由解析之后、历史图片裁剪之后、工具循环守卫之前执行一次，覆盖三个
  直连出口；与运营提示模式（透传/追加保留规则，替换丢弃）的既有语义一致。
- 47 包全绿、四包 `-race` 绿、新增 14 项测试。

## 2026-12-31 —— P8 第六十三片：历史图片保留轮次接线

- 请求进入上游前按「历史图片保留轮次」（`image_retain_rounds`，默认 2，
  0 关闭）裁剪旧图：只统计 user 消息回合，从末尾倒数的第 N 个 user 回合
  为截止点，更早的图片全部移除并在该消息文本后追加「此处原有 K 张图片，
  已按历史上文保留轮次省略」说明（已有同标记不重复堆叠）；保留窗口内同一
  图片来源（按 URL）最多保留最近 3 份。
- 裁剪在路由解析后、工具循环守卫之前执行一次，覆盖三个直连出口与所有
  提供者；移除旧图后消息文本与图片计数如实回传，不修改调用方原始请求。
  运行时设置为空或开关为 0 时请求保持原样；开关本身由控制台设置页与
  运行时设置端点既有能力承载。
- 46 包全绿、四包 `-race` 绿、新增 15 项测试。

## 2026-12-31 —— P8 第六十二片：同步旧版 12-31 修复（Vibe 采样/错误归类 + 外接侧车历史保真）

- Vibe 适配器：`temperature=0` 的贪心采样固定向上游发送 `top_p=1.0`（不再透传
  调用方值或省略；旧版实测省略会让部分模型默认低于 1 并撞 400/3054）；上游
  HTTP 400 归类为不可重试的请求参数错误（400 `invalid_request`），不再落入
  502 上游错误导致换号重试。
- 外接侧车出站补齐历史保真：用户消息的图片编码为多模态内容片段（文本在前、
  `image_url` 带 `detail` 在后；纯文本消息仍保持字符串形态），本地 `file:`
  路径图片一律不上传，纯图无文字消息给非助手角色非空占位；调用方回放的助手
  `reasoning_content` 原样透传，并按裸模型名对 GLM/Kimi 等家族镜像出
  `reasoning`（没有回放就不伪造）。
- 协议解析：聊天与 Responses 输入在助手消息上读取 `reasoning_content` 或
  `reasoning` 写入规范化请求；侧车出站前的工具历史整理改走与原生适配器相同
  的全链路（合并相邻并行调用 → 提前的工具结果归位 → 提示消息隔断的调用/结果
  重新打包 → 配对修复 → 空文本填充 → 思考链镜像），不再把错位或被提示隔断的
  真实工具结果当孤儿丢弃。
- 45 包全绿、三包 `-race` 绿、新增 11 项测试。

## 2026-12-31 —— P8 第六十一片：提交承诺守卫

- 新增提交承诺守卫（旧版 `core/commit_guard`）：一个回合只输出文本、没有任何
  工具调用，且文本尾部（去空白后最后 400 字）命中中英文「接下来去做 / Let me
  now run…」等承诺句式、同时不含「已完成 / 等你确认 / Shall I…」等否定句式
  时，视为说而未做的未完成回合。
- 命中后网关自动续发一次同一请求：把刚才的文本回合记为 assistant 消息，追加
  一条 user 提示要求立即用工具调用执行；续发回合的事件继续写入同一响应流
  （或同一份缓冲文档），客户端无需重发。工具调用回合、普通文本、空文本不触发；
  `commit_guard_continuations=0` 关闭（默认 1，与旧版一致仅续发一次；运行时
  设置缺失时仍按默认 1）。
- 45 包全绿、四包 `-race` 绿、新增 20 项测试。

## 2026-12-31 —— P8 第六十片：工具循环守卫接线

- 新增工具循环守卫（旧版 `core/loop_guard`）：在最近 `loop_guard_window`
  个（默认 20）已完成工具回合里，同一「工具 + 参数 + 结果」签名重复达到
  `loop_guard_repeat`（默认 3）次即判定为循环；参数按 JSON 排序键归一化
  （键序与空白不影响），失败结果（`Exit Code: 非0`、`Stderr` 非空、Traceback、
  `Error/ERROR/FATAL/Exception:` 行）不计入，等待/轮询类工具（`wait_agent`、
  `job_output`、`list_agents`、`sleep`、`poll` 等）豁免，只看最后一条用户消息
  之后的回合。
- 命中后只在最后一条工具结果末尾追加一次诊断提示（不删除、不伪造结果、不改
  历史）；重复达到两倍阈值时追加更坚定的提示。同一请求重复经过不会重复追加。
- 三个直连出口（`/v1/chat/completions`、`/v1/messages`、`/v1/responses`）在
  路由解析通过后、转发前统一应用；`loop_guard_repeat=0` 或
  `loop_guard_window=0` 关闭守卫，未初始化设置或阈值不合法时请求保持原样。
- 44 包全绿、四包 `-race` 绿、新增 22 项测试。

## 2026-12-31 —— P8 第五十九片：平台开关门控接线

- 控制台新增 `POST /api/console/platforms/{platform}/enabled`：按平台整体开/
  关，立即生效且跨重启持久化（沿用平台禁用表）。回环守卫、未初始化设置 503、
  空平台 400、未知平台 404（按已配置 provider 的平台名核对）；`enabled` 缺省
  为开并按旧版真值口径解析（非空字符串为真、0 为假）；应答含
  `ok/platform/enabled/runtime/providers[]/native_started[]`。
- 关闭平台后：`/v1/models` 立即过滤掉该平台条目（按条目 `platform` 字段、
  再 `owned_by`、再 id 前缀归属）；模型解析、预检与候选筛选跳过该平台；只被
  禁用平台服务的模型请求返回 400 `platform_disabled`（说明在控制台哪一开关
  重新开启）。重新开启后列表与解析立即恢复。
- 43 包全绿、三包 `-race` 绿、新增 8 项测试。

## 2026-12-31 —— P8 第五十八片：运行时设置全量文档与平台开关

- 运行时设置文档补齐到 25 个开关（此前 7 个）：新增搜索预取、工具输出压缩/
  归档、图片保留轮数、每日活动模型/开关/小时、WorkBuddy 测试模型、Agent 规则
  与记忆提示（平台列表、项目路径）、守卫（commit continuation、loop guard
  重复/窗口）以及平台禁用表；读取、保存、控制台运行时设置端点与默认值均与
  旧版对齐（含取值范围与枚举过滤）。
- 新增按平台的禁用/启用表及查询接口（平台名去空白去重、持久化、幂等），
  空名不生效。
- 43 包全绿、两包 `-race` 绿、新增 4 项测试。

## 2026-12-31 —— P8 第五十七片：OpenAI `/v1/responses` 第三出口

- 网关新增 `POST /v1/responses`（OpenAI Responses 协议）：直连引擎支持流式
  （`response.created` → `output_item.added` / `content_part.added` →
  `output_text.delta` → `output_text.done` / `content_part.done` /
  `output_item.done` → `response.completed`，含 `function_call` 工具项的
  `function_call_arguments.delta/done`）与非流式（单条 `response` JSON 文档，
  含 `output` 数组与 `usage`）；passthrough 模式本地校验后原样转发到旧网关。
- 流式路径改为逐帧 writer 驱动，与非流式/整包渲染共用同一套语法；流中错误
  以 `response.failed` 帧收尾，流前错误仍为真实 HTTP JSON 错误。
- 鉴权（Bearer 或 `x-api-key`）、`require_stream` 仅流式开关、错误码呈现与前
  两个出口一致；43 包全绿、三包 `-race` 绿、新增 14 项测试。

## 2026-12-31 —— P8 第五十六片：grok 流式工具调用下标稠密化接线

- grok 的回复流现在经每回合独立的流驱动输出：上游 Responses 事件里的工具调用
  下标（`output_index`，可能因推理项占位而从 1 开始）会被重编号为 0 起的稠密
  下标，同一调用的参数增量与它的声明落在同一位置；多个调用保持顺序。
- 尾部未以空行收尾的帧会被冲刷交付；上游未显式结束时回合以一条结束标记收尾。
- 43 包全绿、两包 `-race` 绿、新增 4 项测试。

## 2026-12-31 —— P8 第五十五片：grok 每账号出口与出口池继承

- grok 直连请求现在从账号自己的出口（`proxy`）发出；账号未声明出口时按旧版
  `_exit_for` 规则继承同池兄弟账号的出口，单账号池再回退到 provider 级
  `proxy` / `egress_id` 槽位；槽位名失效或停用时退到第一个启用的槽位，不再
  静默走直连。续期（OAuth token 端点）与聊天回合使用同一套出口选择。
- 网关启动时读取 `config.toml` 的 `[[egress]]` 出口槽表（`id`/`proxy`/
  `local_address`/`label`/`enabled`/`subscription`），再合并状态目录下
  `egress_slots.json` 的运行时槽位；出口池按注册顺序稳定解析。
- 出口声明支持内联代理、槽位 id 与本地源地址；环境变量 `HTTP_PROXY`/
  `HTTPS_PROXY` 不再被 grok 请求采用（仅账号/槽位声明的出口生效）。
- 43 包全绿、三包 `-race` 绿、新增 15 项测试。

## 2026-12-31 —— P8 第五十四片：Anthropic `/v1/messages` 第二出口

- 网关新增 `POST /v1/messages`（Anthropic Messages 协议）：直连引擎支持流式
  （`message_start` → `content_block_start/delta/stop` → `message_delta` →
  `message_stop`，含 thinking 块、`tool_use` 块与 `input_json_delta`）与非流式
  （返回单条 `message` JSON 文档，含 `content` 块、`stop_reason`、`usage`）；
  passthrough 模式本地校验 Anthropic 请求体后原样转发到旧网关。
- 凭据读取与旧版对齐：`Authorization: Bearer` 优先，Anthropic SDK 惯用的
  `x-api-key` / `api-key` 头在无 bearer 时生效（对 `/v1/chat/completions`
  同样生效）。运行时设置新增 `require_stream` 开关（默认关）：开启后非流式
  请求被拒为 400 `stream_required`，并在控制台运行时设置端点可读写。
- 非流式 `/v1/chat/completions` 直连请求现在返回一份 `chat.completion` JSON
  文档（此前仍按 SSE 回包）；流式行为不变。
- 错误口径：首帧即错误或非流式遇错一律为真实 HTTP JSON 错误（经事件错误码表
  呈现），已开始输出后的错误在 Anthropic 流内以 `event: error` 帧收尾。
- 43 包全绿、六包 `-race` 绿、新增 22 项测试。

## 2026-12-31 —— P8 第五十三片：codearts 每账号并发席位与并发已满（pool_busy）呈现

- codearts 直连线路为每个账号维护独立的并发席位预算（每账号最多 2 个同时在途
  请求，上游上限 3 个、留 1 个余量）：每个回合在完成令牌续期之后、发出上游
  请求之前占用一个席位，无论正常完成、上游报错、响应校验失败还是输出中断都
  原样归还；一个账号满席不影响其他账号自有预算。服务端有状态账号池与无状态
  文件的 bundle 凭据都使用按提供者隔离的共享席位表，跨请求生效。
- 席位等满 5 秒仍无空位时，该回合以旧版 `pool_busy` 错误结束（适配器层
  429、`rate_limit_error`、`Retry-After: 5`、文案「CodeArts 账号并发已满
  （2/2），请稍后重试」），不触达上游、不尝试兄弟账号、不记积分冷却、也不把
  整个提供者标为冷却。对客户端呈现为 HTTP 502 JSON 错误（`pool_busy`、
  `upstream_error`，不转发 `Retry-After` 头）。
- 43 包全绿、`-race` 三包绿、新增 12 项测试。

## 2026-12-30 —— P8 第五十二片：codearts 积分耗尽墙、递增冷却阶梯与回合内轮换

- codearts 直连把「积分已耗尽」类业务拒绝（HTTP 400/402 携带 `TM.00001050`、
  `credit_exhausted`、「积分已耗尽」「积分不足」等标记，或 SSE 错误帧）归为积分墙：
  适配器层返回 429 `credit_exhausted` 并给出 600 秒重试提示，不再误判为请求无效；
  节奏限制、并发已满、未购买套餐、凭证失效、客户端错误码的优先级都排在它前面。
- 撞墙账号进入递增冷却阶梯：首次停泊 600 秒，之后每次连续撞墙翻倍，封顶 3600 秒，
  连续计数封顶 6；冷却截止时间与连续次数写入受管账号状态文件，跨进程重启保留，
  自动令牌续期写回同一行时不会擦掉停泊记录。账号恢复后真正产出 token 的回合会把
  连续次数与冷却截止清零并落盘；只有错误帧的回合不算恢复。
- 存在受管状态文件时 codearts 改为账号池调度：按轮换游标选可用账号，跳过停用、
  不可续期、已停泊以及共享额度守卫标记为耗尽的账号；同一回合内某账号撞积分墙会
  立即停泊并换到下一个兄弟账号，单回合最多探测 4 个账号，其余失败（普通 400、
  普通 429、并发已满等）不换号也不停泊。全部已停泊时新回合返回无可用账号；
  本回合探测过的账号都撞墙则返回池级积分墙提示，不重试、不把整个提供者标为冷却。
- 网关对客户端的呈现保持旧版路由口径：适配器内部的 429/503 经路由事件映射后为
  HTTP 502 JSON 错误（`credit_exhausted` 或 `no_capacity`，类型 `upstream_error`，
  不附带 `Retry-After` 头）。43 包全绿、新增 38 项测试。

## 2026-12-30 —— P8 第五十一片：grok 账号池轮换、每账号节流与撞墙停泊

- grok 直连线路在受管状态文件存在时改为账号池调度：每个回合按游标轮换到下一个
  可用登录（停用、吊销、无令牌的跳过；过期但可续期的照常选中并在发送前续期），
  同一回合内撞上免费额度滚动窗口（429 `subscription:free-usage-exhausted`）的
  登录被停泊 30 分钟并把轮换位置让给兄弟账号，其余错误不换号、不限流错误不
  停泊。
- 每个登录独立按 `60 / max_rpm` 秒节流（缺省每秒 2 次），一个账号的窗口不影响
  另一个。停泊写入状态文件时只合并该行的暂停戳，不覆盖其他进程写入的新账号或
  兄弟轮换；提供者配置 `quota_ttl_seconds` 时同时在状态目录的
  `guards.json` 记下余额 0（usd）的额度墙，停泊过期后仍按 TTL 跳过该账号。
- 池级拒绝按旧版信封呈现：全部暂停时 HTTP 429 `quota_exhausted` /
  `rate_limit_error`，`Retry-After` 为最早重开时刻的整秒数；没有任何就绪账号时
  HTTP 503 `no_capacity` / `server_error`；同一回合所有账号都撞墙时最终返回
  上游错误对象的 402 `quota_exhausted` / `quota_error`，不重试、不冷却整个
  提供者。无状态文件的 bundle 冒烟凭据保持单发。43 包全绿、新增 33 项测试。

## 2026-12-30 —— P8 第五十片：grok 直连 401 免费重放与静默续期落盘
- grok 直连线路的访问令牌被上游拒绝（401）时按与旧版一致的顺序自愈：先用
  同一令牌免费重放一次（401 表示上游没有开始回合，而续期会花掉一次性刷新
  令牌），第二次仍是 401 才静默续期一次并用新令牌重放；续期失败或账号不可
  续期时按 legacy 信封返回 401 `auth_expired` / `authentication_error`。
- 令牌进入到期前 300 秒窗口且可续期时在回合前先续期（失败被吞，仍用旧令牌
  尝试）。每个请求携带模型覆盖头与会话标识头（会话 ID 优先，其次账号已有值，
  否则生成 `cid-<uuid>` 仅用于本回合）；续期成功后新访问令牌、轮换后的刷新
  令牌、到期时间与 JWT 身份写回，吊销判决同样落盘，传输错误与冷却中的失败
  绝不记吊销。修正了过期提前量（60 → 300 秒）与长中文错误体按字符截断。
- 网关按 provider 持有 grok 常驻登录与状态池，仅当受管状态文件存在且含可用
  账号时启用续期；bundle 冒烟凭据不接线、不触发令牌交换。并发 401 只交换
  一次刷新令牌。43 包全绿、新增 22 项测试。

## 2026-12-28 —— P8 第四十九片：直达线路 401 自动续期与令牌轮换落盘
- vibe 与 codearts 直连线路在访问令牌被上游拒绝（401）时自动续期一次并重放
  原请求：vibe 先读取签发方的 OIDC discovery 找到令牌端点，用刷新令牌换新
  令牌；codearts 用账号绑定的 DPoP 密钥签名向 STS 换取新的临时密钥并重新签名。
  重放结果即为终局，不再二次续期。
- 只记真判决：vibe 仅在令牌自带可读签发方标识时才把 `invalid_grant` 记为吊销；
  codearts 的 DPoP 时钟偏差（STS5.1804）不再被误判为登录失效，而是按响应
  Date 头校准时钟后重签一次，任何网络/5xx/时钟错误都不会清除或作废刷新令牌。
  过期且无法续期的账号在发请求前直接提示重新登录。
- 并发同一账号的多个 401 只触发一次令牌交换；续期后的新凭据（含 codearts 的
  DPoP 密钥与吊销判决）原子写回账号文件，重启后直接沿用，不重复消费一次性
  刷新令牌。vibe 的刷新令牌可落盘、续期出口与冷却老化、codearts 状态文件
  读写与身份恢复均已移植，43 包全绿、新增 43 项测试。

## 2026-12-28 —— P8 第四十八片：上游失败分类与流式错误呈现
- 直连 vibe、codearts 线路的上游失败按与旧版一致的网关语义分类：vibe 的
  401/402/403（含模型超套餐 1910）/404/422/429/5xx，codearts 的并发已满、
  未购套餐、登录态失效、端点下线、客户端拒绝、限流、5xx 与 200 伪成功错误体，
  各自得到正确的状态码、错误码、错误类型与可读消息（含 429 的 Retry-After 头）。
- 路由层在首个真实内容帧之前不写任何响应字节：预流失败以真实 HTTP 状态和
  JSON 错误信封返回，重试耗尽后按分类判决冷却平台；已经开始的流保持 200 SSE，
  失败以流内 error 事件帧加终止标记收尾。grok 的内容审核拒绝与 403 权限错误
  正确区分，codearts 网关 HTML 403 不再误判为账号风控。
- codearts 流新增静默失败守卫：HTTP 200 但无任何内容帧报 empty_stream，上游
  实际服务模型与请求不符报 model_substituted；流内错误帧之后仍送达的用量帧
  不再丢失，整条流只发一个终止事件。grok 429 补默认等待时间，网关 HTML 错误页
  正确归类为风控。46 例全绿。

## 2026-12-23 —— P8 第四十七片：转发路径接入路由级重试执行器
- 外部线路与全部原生直连线路（zcode、qoder、vibe、codearts、grok、workbuddy）
  的转发都套上路由级重试执行器，参数与旧版一致：最多 2 次尝试、单次退避上限
  2 秒、仅对 5xx 与网络类故障且首事件尚未发出时重试；限流、配额、账号停用/封禁、
  契约类错误与已开始的流一律不重试。每次尝试都是全新一次上游请求，重试前记录
  一条警告日志（平台、错误码、分类、第几次、等待秒数）。
- 失败判决随上游错误对象传递（zcode 系列、qoder、grok、workbuddy、sidecar），
  路由重试耗尽或判定不可重试时，由执行器的终态回调拿同一份判决武装平台冷却门，
  不再从错误码二次猜测；消费方写流失败不重放、不冷却平台。
- workbuddy 每次尝试重新取账号池快照并回写，前一次失败对账号的冷却对下一次
  尝试可见。14 例全绿。
## 2026-12-23 —— P8 第四十六片：请求路径接入平台冷却门与路由前拒绝

- 直连路由在提交流式响应之前完成解析与平台级冷却检查：模型无路由 400
  model_not_served、仅停用平台 503 provider_disabled、未配置平台 501
  not_implemented；平台冷却中按旧语义分流（限流饱和 429 provider_cooling 带
  Retry-After、配额 429、其余 503 no_capacity 不带 Retry-After、模型级配额
  429 且不连坐同平台其他模型）。
- 上游失败重试耗尽后按分类判决武装平台冷却；契约类错误不武装；多密钥路由
  单密钥 429/配额不牵连整条路由；判决随上游错误对象传递。
- 20 例全绿。
## 2026-12-23 —— P8 第四十五片：控制台监控与请求流水端点

- 新增 /api/console/metrics 与 /api/console/requests 两条只限回环访问的控制台
  端点，与旧控制台页面读取的数据形状一致：窗口化指标、错误预算、告警与未接线
  规则清单，以及带 UTC+8 本地时间戳的最近请求流水。
- 服务注册表内置平台级冷却门（默认参数与旧版一致），并暴露平台 id 列表与冷却
  快照供指标端点使用。11 例全绿。
## 2026-12-23 —— P8 第四十四片：摘要压缩接入开关与 X-Apihub-Compacted 响应头

- 外部线路的摘要式历史压缩正式接线：开关开启且为摘要模式时，先用同一模型、
  同一密钥池发起一次非流式接单请求，成功且确有收益才替换旧段；失败、无收益
  或低于触发阈值时历史原样发出。截断模式保留并记录节省。
- 直连响应新增 X-Apihub-Compacted 头（仅在确有删减时出现），流式响应改为首帧
  到达后才写响应头，使该头能随首发字节下发；每请求独立报告槽，并发不互串。
- 修正消息体 content 的序列化类型，使压缩器能读到文本。11 例全绿。
## 2026-12-23 —— P8 第四十三片：压缩报告头与压缩抑制

- 新增压缩报告：层级、改写前后消息数与 token 估算的机器可读值，仅在实际
  删减时才产生；后执行的层级覆盖前层，可按请求隔离或走进程级默认槽。
- 新增压缩抑制作用域：摘要轮内单向关闭压缩，避免摘要请求再次触发摘要；嵌套
  不会提前解除，panic 也会清除，多个作用域互不干扰。13 例全绿。
## 2026-12-23 —— P8 第四十二片：摘要式历史压缩

- 新增摘要式历史压缩面：八节结构化交接单提示词、用户原话逐字回填（按条与总量双预算、新话优先）、压缩前完整历史快照（内容寻址 `<日期>/<sha16>.history.txt`，失败静默返回空）、保护前缀与工具批次安全切分（尾部不以 tool 行开头）、摘要询问形态（预算内原样复用前缀缓存、超限回退渲染转录），以及永不抛错的收口（低于触发/无摘要器/摘要失败/空摘要/无增益均原样返回）。32 例全绿。
## 2026-12-23 —— P8 第四十一片：ctxtrim 丢中段裁剪与上下文溢出识别

- 补齐上下文裁剪的「丢中段」策略：超阈值时保留开头 system/developer 与
  指令承载行、保底最近 8 条、按目标字符数从后往前回填、切口遇 tool 行
  前移避免孤儿；图片不计字符数；另附上下文溢出识别与中文拒绝文案。8 例全绿。
## 2026-12-23 —— P8 第四十片：workbuddy-native 直连注册

- 新增 workbuddy-native 直连转发：注册表按 provider 维度持有账号池、轮转
  指针、并发槽、信用占用、抢救缓存、刷新门、日汇总与估算缓存；每轮克隆账号
  表执行并回写，失败按分类决策映射状态码（无账号 503、池忙 429）；账号存储
  支持 `.key` 静态解密与旧目录只读回落；provider 配置表新增 listed_models /
  exclude_models / max_concurrent / queue_timeout_seconds / account_file /
  legacy_account_file；修正直连处理器对 native kind 的「无 provider」误判。
  10 例全绿。
## 2026-12-23 —— P8 第三十九片：workbuddy 登录 HTTP 传输与池刷新回调

- 登录面的生产 HTTP 传输：按名排序 query 与请求头、JSON body、状态透传、
  坏 JSON 降级为 nil、传输/序列化失败返回负状态；池级一次刷新回调：按账号
  单飞（60 秒内新令牌不重复换票）、成功后轮换令牌并清撤销/禁用判定、终态
  失败记撤销并禁用、可重试失败不动账号。8 例全绿。
## 2026-12-23 —— P8 第三十八片：运行时提示词两键

- 运行时设置文档新增运营提示词 `system_prompt` 与模式 `prompt_mode`
  （passthrough/append/replace 三态，未知值读回落 passthrough、写静默拒绝），
  Save/View/控制台读写端点一并带出；body 与 query 合并、query 优先规则不变。
  3 例全绿。
## 2026-12-23 —— P8 第三十七片：workbuddy 账号池流式编排

- 池级一次请求的总装：会话键优先、无名时按消息头派生亲和键并跨头部变化
  携带绑定；每个候选经抢救阶（replace 模式不抢救）+ 单次 401 刷新；首个事件
  后不换号、指定账号不轮转、可重试失败才轮转并记失败/降级亲和；服务成功后
  清模型墙、绑定会话、释放信用占用与并发槽。8 例全绿。
## 2026-12-23 —— P8 第三十六片：workbuddy 日常活跃日志

- 日常活跃运行记录追加到 accounts 目录旁的 activity.jsonl：时间、账号、标签、
  任务与中文任务名、成功标记、截 500 字符的消息及附加字段；写失败不打断活跃
  任务；读取只看最后 2000 行并跳过坏行；按 1d/7d/30d 范围、账号、任务、结果
  过滤并按新到旧返回，条数夹 1..1000。6 例全绿。
## 2026-12-23 —— P8 第三十五片：workbuddy 日守卫台账汇总与估算缓存

- 日守卫的“今日消耗”从 usage.jsonl 汇总（本地零点起、按平台与账号过滤、
  60 秒缓存），token/积分上限因此可跨进程沿用同一份事实；单次请求积分预估
  读同台账（同平台同模型的最高积分/token 比 × 4096 或显式输出上限，无样本
  回落运营底线，60 秒缓存），管线按候选轮转前把汇总写到账号表。9 例全绿。
## 2026-12-23 —— P8 第三十四片：usage 台账读取与 metrics/SLO 面

- 从 usage.jsonl 读台账（跳过坏行、剥行首 NUL、since 过滤）、最近请求（按时间
  倒序、条数夹 1..500、北京时间戳）、nearest-rank 百分位、窗口指标（成功率、
  延迟与首字 p50/p95、限流与风控计数、按平台拆分）、7 天错误预算（剔除非网关
  过错的 model_not_entitled）、告警规则（全平台冷却、成功率阈值、限流/风控尖
  峰、预算耗尽/偏低，文案全中文）、控制台快照。25 例全绿。
## 2026-12-23 —— P8 第三十三片：workbuddy 11-128 抓取转储

- 运营者显式开启（环境变量 1/true/yes/on）时，渠道拦截把当次账号、模型、
  阶名、状态、响应（截 4000 字符）、请求头（Authorization 脱敏为
  `Bearer ***`）与请求体写成 JSON 到 data/logs/workbuddy-capture，按时间戳
  命名并只留最新 50 份；单次请求的渠道拦截分支自动接线。6 例全绿。
## 2026-12-23 —— P8 第三十二片：workbuddy 模型目录

- 上游 `/v3/config` 目录文档解析：模型行元数据（上下文/输出上限/思考级别/
  采样/供应商/描述）、促销窗口与折扣生效价、订阅档、免费/付费双胞胎按
  ModelRateLimitCap 折叠（列免费、付费仍可按名解析）、媒体模型跳过；缓存
  落 accounts 目录旁、6 小时 TTL、失败保留旧目录，冷启动回落随包快照；目录
  条目别名过滤、文本模型图片能力校正、`/v3/config` 拉取（Bearer + 用户/
  域名/产品头，失败返回 0）、按模型名查条目与免费判定、模型列表（排除名单
  大小写不敏感、* 不成行、未知声明 id 出裸行）。27 例全绿。
## 2026-12-23 —— P8 第三十一片：workbuddy 单号抢救阶与一次刷新

- 单账号内的渠道拦截抢救与 401 重试：仅缓存非空时查抢救阶，命中阶再被拦
  截即逐出并回落原文；原文成功清该形状记录；replace 提示模式不自动抢救；
  否则按三阶顺序改写系统提示，命中即记缓存，非渠道错误立即终止，三阶全
  败报渠道拦截；401 刷新凭证一次并重试原文一次，刷新不可用报凭证过期。
  7 例全绿。

## 2026-12-23 —— P8 第三十片：workbuddy 单号单次请求

- 单账号单次尝试：先组请求体（被拒直接 400 不跑传输）；成功解码 SSE；
  401 标记凭证过期由调用方刷新重试一次；400/403 带 11128 标记渠道拦截
  交系统提示改写（绝不换号）；其余状态走业务码优先的分类并解析等待与
  重置时刻；传输超时带相位与读预算、掉线/连接失败归同一可重试码并带
  类型名。旧 3 例 + 9 例全绿。

## 2026-12-23 —— P8 第二十九片：workbuddy 请求体组装

- 请求体按旧顺序总装：图片预检 → 系统提示净化 → 工具批次合并/结果重排/
  repack → 配对修复 → 空文本补齐 → 工具实参清洗 → 思考回填与镜像 →
  运营提示 → 补首行 system → 抢救阶 → 可选压缩 → 再修复 → 上下文预估
  拒绝；字段含 usage 选项、目录上限的 max_tokens（gpt 钳 16）、采样、
  stop 去空、按请求的思考字段、清洗并过滤后的 tools（none 摘表）、
  response_format。旧 8 例 + 9 例全绿。

## 2026-12-23 —— P8 第二十八片：全局提示词三模式

- 运营级系统提示词三模式：passthrough 逐字节不动（未知模式同样处理）、
  append 运营提示在前并合并客户端多行 system/developer、replace 仅留一
  行运营提示且无 system 时插入队首；空提示在 append/replace 下回落内置
  默认提示而非静默失效；提示词上限 64 KiB。旧 9 例全绿。

## 2026-12-23 —— P8 第二十七片：workbuddy 工具 schema 与实参卫生

- 工具参数 schema 递归剥 `$schema` 与布尔形 draft-04 排他边界（数值形
  保留）、输入不被改写；assistant 工具实参归一为 JSON 字符串（对象/数
  组序列化成 Python 口径带空格文本、空串变 `{}`、不可解析重置为 `{}`
  并计数）；过滤不可命名工具（超长/点号/空名/重名）而不改名；工具 schema
  资产只读加载、缓存、缺失退化为空。旧 11 例 + 9 例全绿。

## 2026-12-23 —— P8 第二十六片：每模型思考控制

- 按模型声明表与族回落解析思考级别：客户端没发级别就留上游默认；能关
  思考的模型收到 off 才输出 disabled，不能关的回退默认级别；未声明的
  级别回默认级别；固定级别模型无 effort 选择器；平台限定 id 与裸 id
  同表；附 25 个模型的上下文/最大输出表。旧 7 例 + 3 例全绿。

## 2026-12-23 —— P8 第二十五片：工具配对历史修复

- 三遍修复工具调用配对：丢孤儿结果与重复 call id（留首）、给缺结果的
  调用补占位（放在真结果之后）、把上游校验器拒绝的名字换成可发送占位
  名但保留调用 id 与配对；另含深度思考模型的 reasoning_content 回填、
  多族系 reasoning 拼写镜像、空文本块补单空格、相邻工具调用合并、早到
  结果与闯入者的重排。旧 13 例 + 5 例全绿。

## 2026-12-23 —— P8 第二十四片：system prompt 指纹净化

- 只改 system 行的第三方 CLI 自述句（Claude Code / Codex CLI / 裸
  Claude Code 三条锚定整句的正则），替换为一行中性开场白并返回命中
  列表；user 行与工具结果永不改、重写时复制、content 文本块同样处理；
  普通提示词逐字节不动。旧 6 例 + 1 例全绿。

## 2026-12-23 —— P8 第二十三片：workbuddy stream 编排

- 轮转编排落地：可重试失败在首事件前换号、首事件后绝不重放、pinned
  账号不轮转；每次选号推一次守卫；RPM 窗与并发槽（满则转号）、满槽是
  pool_busy 429+5s 而不是 no_capacity；池空与全号模型日限两种拒绝带
  最早恢复时刻；预扣押金加上/释放；成功才绑定会话并跨头变化桥接、失败
  降级不解绑。旧轮转 4 例 + 8 例全绿。

## 2026-12-23 —— P8 第二十二片：会话亲和键派生

- 未带会话键时用会话开头哈希派生稳定亲和键：头长只长一次（开场 2 条、
  首条助手回复后 3 条），空消息与非文本部（签名图片 URL）不参与，客户
  端显式键永远优先；头变化那一轮用「上一轮实际列表」的旧键桥接绑定，
  其余轮不出桥；摘要与旧版字节级一致。旧 10 例 + 1 对齐例全绿。

## 2026-12-23 —— P8 第二十一片：workbuddy 渠道拦截三阶抢救

- 渠道拒（400/403 + 11128/11-128，状态码与错误码同时满足）时按三阶
  重写 system：拆段 → 去 system → 一行中性提示；未知阶段原样返回、
  user 内容永不改。阶段缓存 30 分钟 / 1024 条 LRU，空缓存跳过哈希，
  缓存命中仍被拦立即可失效，指纹覆盖 realm/model/prompt_mode/system/
  tools。旧 17 例全绿。

## 2026-12-23 —— P8 第二十片：workbuddy 手动刷新按钮面

- 控制台刷新按钮：取锁但不走 60 秒短路（上游已吊销的凭据仍真打一次）、
  点击清掉旧判决、无刷新令牌给出重新登录提示、失败给账号原因或通用
  兜底、未知账号是缺 id 拒绝而非服务端故障、uid/nickname 都能索引且
  并发点击仍单飞。旧 4 例 + 2 例全绿。

## 2026-12-23 —— P8 第十九片：workbuddy SSE 解码

- 纯 OpenAI SSE 解码：data 行提取、[DONE] 终止、坏 JSON 与非 data 行
  跳过；error 帧即错误事件并终止；usage 块把 quota 窗口记回账号（重置
  来源标上游）、缓存/推理 token 多拼写回落、credit 数值字段透传；工具
  调用分片带 id/name/参数；收尾恒发 done。旧 5 例 + 3 例全绿。

## 2026-12-23 —— P8 第十八片：上游错误整形

- 业务码先于状态分类（429 带 6004 是模型日限不是限流窗、403 带 11140
  是封禁不可重试、裸 500 可重试）；400 无论挂什么码都不冷却（调用方
  body 错，复写为 client_error/contract_error/action=none）；上游等待
  与重置时刻随错误体附上；判决视图直接喂记账。旧 4 例 + 3 例全绿。

## 2026-12-23 —— P8 第十七片：候选排序与选号

- 无会话键按轮转游标转圈（避免总压第一个号）；有会话键时绑定号最优先、
  无绑定用确定座位、其余交到期层重排；冷却/封禁/凭证缺失/过期/模型耗
  尽/信用守卫（免费模型跳过信用两条）逐层过滤；守卫每次选号都推、账号
  覆盖值 0 不塌缩；到期层泛型化接入。旧 7 例 + 4 例全绿。

## 2026-12-23 —— P8 第十六片：账号守卫表

- 每守卫整数且 0 为关；平台覆写 nil 继承、显式 0 仅此平台关；未知键
  不入表、垃圾/负数归零、坏文件回落出厂表、单锁保读写不交错；默认
  保留积分 30 / 份额帽 70 / 到期窗口关；刷新间隔 0 有意义、钳位
  [0,168]；窗口 30 天上界与 100% 份额上界。旧 10 例全绿。

## 2026-12-23 —— P8 第十五片：到期积分优先层

- 到期积分优先：只看正常且有余额且未过期的包；权重按真实到期时刻每
  次重算（urgency 取平方根、量取对数、上限 100）；窗外靠 10-20% 稳定
  淡出带；按份额预测式封顶防单号独吞、永不清空池；窗口关即恒等。旧
  12 例 + 2 例全绿。

## 2026-12-23 —— P8 第十四片：workbuddy 签到状态缓存板

- 签到状态成功缓 5 分钟、失败只缓 30 秒；条目按令牌分键（换令牌即
  重抓，旧答案不泄漏）；强制刷新恒旁路；未命中的并行抓取（最多 8
  个）且保持原目标顺序；探针返回空/抛错/缺失都不把卡弄崩。旧 1 例 +
  6 例全绿。

## 2026-12-23 —— P8 第十三片：workbuddy 桌面凭据发现

- 只读发现客户端留在盘上的凭据（双产品前缀、同 uid 最新赢、按时间降
  序）；令牌是信封时如实报告「需要钥匙」而不是隐藏；坏文件跳过；明文
  行可导入为账号存储接受的载荷，加密/无令牌/无 uid 各自给原因。旧 6
  例 + 2 例全绿。

## 2026-12-23 —— P8 第十二片：登录态轮询与令牌续期

- 登录态由上游铸造（POST auth/state）、令牌轮询与资料调用是两条不同
  路径、待定码 11217；续期从 X-Refresh-Token 头读令、只有 401/403 与
  无刷新令牌算终态（传输错与 200 无令牌不算）、双重嵌套应答、按
  realm 切换身份/UA/Origin；每账号串行续期（拿到锁后重查余量）单飞
  只花一次令；到期账号批量续期按余量跳过。旧 18 例全绿。

## 2026-12-23 —— P8 第十一片：workbuddy 账单端点与积分整形

- 账单端点解析：`data.Response.Data.Accounts[]` 精确字段优先、缺边
  推导、四态（用尽/过期/将过期/正常）、用尽沉底按到期升序、最早期行
  与 plan 名；包时间接受本地串与秒/毫秒 epoch、解不出不造假；401 刷
  新一次再试、各类失败带原因不抛；60 秒读缓存与强制刷新；活动积分包
  只留有日期而且未用完的。旧源码 11 例构造电池全绿。

## 2026-12-23 —— P8 第十片：workbuddy 面板限额板与账号卡

- 限额板分 `daily`（模型日窗）与 `rate`（瞬时停车）两种行、按
  (until,label,model) 排序、`certain` 区分上游陈述与本地午夜估算；
  账号卡状态五态优先级、guard 停车可见、`inline` 出口拼写、重命名
  优先于邮箱显示、三态配额覆盖原样携带。旧 2 例 + 6 例全绿。

## 2026-12-23 —— P8 第九片：模型上限与配额墙记账

- 重置时刻三源（数字 resetAt、英文墙钟、中文墙钟）按 UTC 偏移解析、
  过期即陈旧答案、坏 body 不抛；模型上限 100% 才算墙、过期当场清、
  成功即删（内存+盘）；配额墙按模型停车不冻整号、只有上游陈述的时
  刻才落盘、Retry-After 覆盖默认冷却、封禁跨重启。旧 14 例全绿。

## 2026-12-23 —— P8 第八片：出口槽绑定与出口解析

- 绑定只接受池里存在的启用槽（未知/停用各有错误码并在控制台报错，
  不拖到下一个请求）；`direct` 与空串都表示解绑。解析按账号声明：
  内联代理胜槽、未知/停用/订阅容器报错不静默回落直连、无池时声明
  槽同样报错。旧 2 例 + 9 例全绿。

## 2026-12-23 —— P8 第七片：账号状态台账（跨重启）

- 封禁/改名/出口绑定/配额地板/模型上限/活动日写入独立状态文件（凭
  据文件仍归 sidecar）；启用清封禁、禁用留封禁；显式 0 地板与「继承」
  严格区分；模型上限写时丢过期、读回保留锚点；载入时全量回贴。旧
  纪律 16 例全绿。

## 2026-12-23 —— P8 第六片：按语义分流的重试执行器

- 按失败语义而非状态码重试：管道忙重试、限流交键池（再试会把
  rate_limited 变 NoCapacity）、额度墙不重试；首个事件之后不重放；
  风险判决不进瞬态集；优先用响应挣来的判决（保留 reset_at），无判
  决才按码重建；上游 Retry-After 覆盖阶梯；成功清出口阶梯。旧 12
  例 + 1 例全绿。

## 2026-12-23 —— P8 第五片：出口级瞬时失败退避

- 一次链路抖动记在**出口**而非账号头上：同出口共享计数，秒级阶梯
  （1s 起、翻倍、封顶 15s、0.75–1.25 抖动）而非 N 个 30 分钟账号熔
  断；60 秒重置窗后新一轮从 1s 起步；成功即清零；状态按出口分开。
  旧 3 行 + 5 例全绿。

## 2026-12-23 —— P8 第四片：qoder 额度池解析与 HTTP 面

- 用量百分比 0-1 比率重标到 0-100（边界 1 按比率，随桌面端口径）；
  每个池各占一行（团队组织池 `cap` 拼写、专属资源包列表、无尺寸丢行
  不做零行）；上游百分比优先、缺失推导；超限缺失按 ≥100 推导、显式值
  按 Python 真值口径。
- 额度 HTTP 面：desktop 身份四头、出口/网络/坏 JSON/非对象均为带原因
  的不可用；60s 读缓存 + 强制刷新旁路。旧 17 例 + 4 例全绿。

## 2026-12-22 —— P8 第三片：双封装解包与 quota 池 HTTP 面

- 两种上游封装（CGI data.Response / AI 网关 code+data）解包成一个形状；
  非零网关码即使 HTTP 200 也判拒绝；CGI 支持顶层 Response，无封装原样
  返回，非对象拒绝。
- quota 两路：web 会话语义（cookie + x-csrfcode 空槽）与 OAuth bearer
  语义（回退顺序 bearer 优先，uid 取自 token claim）；查询 action 必
  须在 body。拒绝一律带原因而非抛错，读数不泄凭据。旧 6 例 + 11 例
  全绿。

## 2026-12-22 —— P8 第二片：cookie 会话账号面与账号池

- 账号指纹只认身份不认轮换凭据（sid/token/skey 等 13 键排除），上
  游回一句话不会让这个号「换个人」；Set-Cookie 吸收即落盘，写盘失败
  不抛但留结果给续期循环；JWT 只解 payload 不验签，解不开＝仍就绪；
  十分钟 stale 窗；软失败 2s 只冷号、硬失败三次翻倍到六小时上限。
- 账号池读不建目录、settings.json 不算号、坏文件不中断、(mtime,size)
  察觉桌面端重写并即时生效（不加 TTL 缓存）、亲和首选后 LRU、Add 接
  管路径与密钥、面板只给 cookie 名不给值。旧纪律 22 例全绿。

## 2026-12-22 —— P8 第一片：账号 lane 滑窗速率池与窗口状态落盘

- 滑动窗不是令牌桶（上游按滚动 60s 记账，桶放行时上游已 429）、
  窗口 61s 含投递抖动余量、禁用 lane 作纯状态载体不泄容量、首选
  指纹钉住保前缀缓存、refund 只退未发出去的槽。
- 窗口状态只落指纹不落凭据、恢复只减容量不造容量、monotonic 转
  unix 戳跨进程换算、时钟可信窗越界整份丢弃。旧纪律 19 例全绿。

## 2026-12-22 —— P7 第二十九片：会话压缩三纪律门面

- off 即不碰、truncate 显式 opt-out 非回退、无总结器响亮报告、失
  败摘要发原样不悄悄截断。旧 5 例照抄全绿。

## 2026-12-22 —— P7 第二十八片：跨平台 RPM 滑窗与配额阻塞守卫

- 60s 滑动窗、超限即拒、零限关闸、line 独立、rpm_gate 预算内放弃；
  quota 单位安全（非 credit 不做地板）、显式 reserve=0 免流模型通
  行、未知余额不猜。旧 5 例照抄全绿。

## 2026-12-22 —— P7 第二十七片：orca 网页目录解析与同步

- 锚点只看结构不看函数名（12-14 改名教训）、数组须闭合、free 标签
  靠 priceRate、只加不删只传价格、无捏造能力。旧 5 例照抄全绿。

## 2026-12-22 —— P7 第二十六片：zcode 静默重登判定与写回

- 流轮询判定（ready 终态/failed/expired/其余续探）、失败文案「重
  新运行登录脚本」不抛、旋转 JWT 写回磁盘保留其余字段。旧 3 例照
  抄全绿。

## 2026-12-22 —— P7 第二十五片：qoder 设备授权与 PAT 兑换链

- PKCE/机器 id 稳定/authorize url 全参数；epoch 四形状+bool 非时
  戳；轮询 4xx 家族=pending、显式否认终态；PAT 只用一次、401
  terminal 不死记超时。旧 11 例照抄全绿。

## 2026-12-22 —— P7 第二十四片：zcode 计费快照整形

- console 契约 available/total/unit 钉、单位 tokens、0 剩余回退算
  术、capability model: 前缀拆、plan 名上卡。旧 3 例照抄全绿。

## 2026-12-22 —— P7 第二十三片：zcode 推理回放与有界缓存

- 会话键显式优先、首条 user 文本锚定；回放块置 assist 首位、双形
  状、自带块不覆盖；TTL 300s + 上限 64，陈旧签名不串对话。旧 7 例
  照抄全绿。

## 2026-12-22 —— P7 第二十二片：orca 能力表、改名映射与账单整形

- 8 条目录逐字、UNLISTED 只兼容旧配置、context_output 全 None、A/B
  族 tier 词表、default 上线前弹出、未提供档位丢弃不夹取。
- 双向模型名映射、未知名过；credit 行头条+used 不可靠；窗口跟
  hunyuan_ai。旧 10 例照抄全绿。

## 2026-12-22 —— P7 第二十一片：qoder 动态模型文案层

- ide-text 缓存读取 + 常量补齐（P5 已 port 双函数不重复）；缺 zh
  回退、display_name 永不改名、目录描述优先。旧 7 例照抄全绿。

## 2026-12-22 —— P7 第二十片：kiro 派生设备身份与控制台卡面

- 注册表值不转发、per-account 派生 UUID v4、env 种子、5 分钟续期
  窗、过期可续仍 ready、crc32 确定性座位。修正 P2 ARN 账号 id 漂
  移（旧源码只查 isdigit）。旧 11 例照抄全绿。

## 2026-12-22 —— P7 第十九片：workbuddy 双 realm 账单签到

- cn/intl 分派严格分离、billing 头不带 X-Agent 家族、线上码优先
  （10001/1001 已签、1002/1003 硬失败）、400+已签到=今日完成、
  rate-limit 头搭乘。旧 6 例照抄全绿。

## 2026-12-22 —— P7 第十八片：workbuddy 账号装载与静态态加密

- AES-GCM 随机 nonce + enc:v1: 标签、错密钥显式失败、密钥文件
  单飞创建。token+domain 双必填、过期/禁用也装载、坏 JSON 跳过、
  操作员改名/egress 绑定装载时重放。旧 7 例照抄全绿。

## 2026-12-22 —— P7 第十七片：workbuddy 信用守卫

- ready 不含地板/日上限（免费流量不可被拒）、BlocksModel 免费/付
  费分离、四规则按序（staleness→阈值→precheck）、在飞积分 hold、
  保留积分三态可辨+负数拒绝。旧 8 例照抄全绿。

## 2026-12-22 —— P7 第十六片：orca 会话亲和与耗尽台账

- SessionKey 首条 user 文本+model、亲和四纪律（指纹/续 TTL/有界/
  失败解绑）、web session 2h 兜底 token、10070100 耗尽记录随周期
  过期、overlay 只降不升。旧 10 例照抄全绿。

## 2026-12-22 —— P7 第十五片：codearts 套餐账本与控制台横排

- 单位读包判别、隐藏行 -1 不进算术、裸日期取当天末刻、STS 过期可
  续仍 ready、吊销 error、缓存套餐名上卡。旧 8 例照抄全绿。

## 2026-12-22 —— P7 第十四片：codearts 账号态与错误词表

- 三缺一即过期、DPoP 存在位、轮转+quota 阻塞不选、每号座位
  MAX_SESSIONS、锁内重查恰一次。
- STS5.1806 专属措辞、业务码压 HTTP、TM.00001041 busy 瞬时、
  APIG.0101 端点下线非权限。旧 12 例照抄全绿。

## 2026-12-22 —— P7 第十三片：vibe 额度双池与单飞续期树

- 401 先点名租户头、402「改模型无用」、429 Retry-After 地板 1s、
  双池并呈 used 派生、非 owner 零花费、猜 client_id 不定罪、空闲
  不耗令牌。旧 13 例照抄全绿。

## 2026-12-22 —— P7 第十二片：zcode 账号装载与 cookie jar

- AccountRecord 9 字段 + 毫秒 expiry 回退 + JWT claims 兜底；
  单文件/目录双载；cookie jar 两形态只留 z.ai 域；FindAccount 唯一
  前缀。旧 6 例照抄全绿。

## 2026-12-22 —— P7 第十一片：qoder 签到与机器身份链

- 身份三级链（env→文件→runtime-info 组件）、cosy-machine* 只在
  真身份、10:00 UTC+8 活动钟、身份缺失先问不提前拒、结果读行不
  读 showCampaign、camel/snake 双拼。旧 6 例照抄全绿。

## 2026-12-22 —— P7 第十片：minimax 签到状态机

- UTC+8 每日一次开窗（00:05 首试）、整平台成功才标日、逐账号
  独立、claim_result=2 判 already、JSONL 账本 checkin/ 子目录。
  旧 10 例照抄全绿。

## 2026-12-22 —— P7 第九片：minimax 额度池整形

- 十进制字符串金额保留小数、多池求和、total=granted 卡片约定、
  早到期先排、expiring≤3 天、天数向上取整、cookie 窗报 reason 不
  报 0。旧 9 例照抄全绿。

## 2026-12-22 —— P7 第八片：minimax 设备授权流

- LoginStart/Poll：device code 校验、pending/slow_down 预期等待、
  账号键 realUserId 优先、identity 失败不连坐。旧 6 例照抄全绿。

## 2026-12-22 —— P7 第七片：minimax 导入链

- 两种形态（auth.json wrapper / console 导出扁平）、缺 accessToken
  即拒、realUserId 优先账本键、无 id 时间戳 uid。

## 2026-12-22 —— P7 第六片：minimax 账号记录与续期锁

- 11 键扁平落盘、realUserId 账本键优先、装载即收养上游 id、
  双文件保留。
- EnsureFresh per-uid 锁 + 锁内重查；终态即清空 refresh token；
  invalid_request 非终态。旧 7 例照抄全绿。

## 2026-12-22 —— P7 第五片：minimax 签名器与 token 响应面

- SignHeaders 捕获配方（yy 全路径覆盖、x-signature 秒级）、手写
  quote(safe="") 编码、GET/POST body 哨兵分法。
- PKCE S256、device/token/refresh 三表单、ApplyTokenResponse 只轮换
  已签发。旧 6 例照抄全绿。

## 2026-12-22 —— P7 第四片：grok console 状态与选池

- StatusOf 全序（revoked 先于 token 检查、quota 独立档、过期可续=
  ready）、CardDetail vendor 原话五档、Pick 游标轮转 + 全墙带最早
  重开（429）。旧 4 例照抄全绿。

## 2026-12-22 —— P7 第三片：grok login 链路

- authorize URL 全参（PKCE S256、grok-cli:access scopes、
  referrer=grok-build）、verifier 永不上线、三登录三 fresh。
- 粘贴 code 三种形态解析、SaveLogin 稳定 agent_id + 出口 proxy 落账
  号。旧 8 例照抄全绿。

## 2026-12-22 —— P7 第二片：grok 账号池

- 单飞 refresh（per-account 锁 + 120s 冷却）：「两并发不重放」「100
  并发 401 只花一个 token」两条旧硬测试原样 port 全过。
- 兄弟 token 收养（终态先重载 state.json 换新 token 重试）、瞬态
  代理回显不判死、revoked 时间戳 persisted。
- state.json 池原子读写（.tmp+rename），缺文件 = 空池。

## 2026-12-21 —— P7 第一片：trae 复核通过 + 共用续期模块

- trae 纯函数面复核：SECRET/HOST/版本/设备对/29 头逐字段与旧真身
  一致，无改动。
- 新增 `internal/core/renewal`：终态/瞬态词汇（瞬态胜终态）、
  600s 裁决冷却、revoked 时间戳周期、网关侧 verdict 库原子落盘、
  NeedsAttention 门控。旧 6 例全绿。

## 2026-12-21 —— P6 第十片：五 kind service native 分派

- Forward 接上 vibe/codearts/grok 三条直连分支（共五 native kind）。
- 凭据经 env bundle：TF_VIBE_BUNDLE（id_token+双 tenant）、
  TF_CODEARTS_BUNDLE（AKSK）、TF_GROK_BUNDLE（access+身份组），不
  落配置。

## 2026-12-21 —— P6 第九片：vibe/codearts 直连客户端 + 双复核

- vibe：POST api.mistral.ai/v1/chat/completions，id_token bearer +
  双 tenant 头；401 Typed。
- codearts：明文 OpenAI body + SDK-HMAC-SHA256 签名 + 业务身份头；
  403 TM Typed。
- 三 Driver 统一「每流一次 terminator」判据（修自己造的跨块双 done）。
- kiro classify 码表对照旧 603-647 逐行一致。

## 2026-12-21 —— P6 第八片：grok/vibe/codearts 流驱动收尾

- grok：ToolSeats 席位表（上游 output_index + reasoning 槽 → 密集
  0 基）+ Driver 空行分块/尾部冲刷/done 兜底。
- vibe：ParseUsage 保留 cached_tokens 分价，service_tier→
  usage_cluster；数组 content + nested thinking 解包；[DONE]/
  finish_reason 双终止一次 done。
- codearts：error_code 假 [DONE] 终结符 → error+done("error")；
  usage-only 块；finish 权威收口。

## 2026-12-21 —— P6 第七片：minimax/orca/workbuddy transport 面

- minimax：12 头指纹（x-api-key 占位）、MessagesURL 实测路径
  /mavis/api/v1/llm/v1/messages、307 区域重定向说明、class 键控重试。
- orca：SplitPrompt 围墙三件套、ACP 信封手拼保序紧凑 JSON、
  input.id 裸 uuid、historyMessages 恒空、桌面 20 字段 setting、
  桥接工具发布。旧 5 例照抄 + 4 例补钉全绿。
- workbuddy：30 头指纹（realm 分流 X-Client-Product、追踪三载体同
  trace、故意不发 X-Device-Token/acp-connection-id）、会话键派生
  conversation id。旧 4 例照抄 + 2 例补钉全绿。

## 2026-12-21 —— P6 第六片：vibe/grok/codearts transport 面

- grok：14 头指纹（token-auth 枚举值）、/responses 客户端、429 补
  Retry-After 20s。旧测试 7 例照抄。
- codearts：业务身份头（Agent-Type PromptCenter 必填）、稳定 session
  id（并发三席）、stream 恒 true、reasoning effort 三档 + 钳制到已
  声明档。旧测试 9 例照抄（常量已按旧真身校正）。
- vibe：id_token 做 Bearer（非 access）、双 tenant 头必填、metadata
  十三字段、tool_call_id 原样透传、parallel 只在有 tools 时发。旧
  测试 8 例照抄。

## 2026-12-21 —— P6 第五片：qoder build_body + 目录 + 直连客户端 + 分派

- `BuildBody`（模板 system/contents 图前文后/model_config 全键/
  chat_context 双写/stream_options 含 usage）与 `ModelKeyFor`
  （display 先、key 后、大小写不敏感、默认兜底）。
- `LoadCatalog` 三层合并（快照→accounts 缓存→upstream）、IDE 文案
  合并、工具消毒四规则（标识符名、object schema、strict false、
  非法丢弃）。
- 直连 `Client.Stream`：编码→COSY→400 队列分档（p3 重建、p4 风控
  403 不等待）→信封事件环；错误包络统一 zcode 的 UpstreamError。
- `qoder.Decode`（反向旋转）。旧 5 例 + cosy 3 例 + 直连 2 例全绿。

## 2026-12-21 —— P6 第四片：qoder COSY 签名会话 + 指纹头

- `CosySession`：RSA-1024 包 AES-128 temp key、info 身份块 AES-CBC
  （key==IV, PKCS#7）、md5 签名覆盖 body+去 /algo 路径、20 头全字面
  指纹（无 cosy-clientip）。
- 旧 test_qoder_native 三例照原样 port（128B 包装、解密验身份、
  签名重算、headers 集），全绿。

## 2026-12-21 —— P6 第三片：service native 分派接线

- `Forward` 派发重排：native kind 不再被 `client == nil` 误挡
  （修了一个真实 404 bug）；`zcode-native` 走直连 Client。
- `zcodeClientFromConfig`：api_key_env 回读 token、TF_ZCODE_ASSET_DIR
  资产锚定 repo 根、资产缺失不崩。
- service 测试 6 例全绿。

## 2026-12-20 —— P6 第二片：zcode 流驱动与直连客户端

- `StreamDriver`：message_start usage 门、message_delta finish、
  thinking 用量回填、上游空答 = upstream_empty_answer。
- `Client.Stream()`：BuildBody → 指纹头 → POST Messages URL →
  classify 错误包络 → SSE 帧喂驱动；HTTPTransport 16 MiB 上限。
- 直连三例测试全绿（指纹双 key/系统三块/401=死凭证）。

## 2026-12-20 —— P6 第一片：zcode 直连 transport 面

- 新增 `internal/adapters/zcode` transport：桌面指纹 22 头（x-api-key
  与 authorization 同 token）、system 三段官方前缀 + 客户端文本拼
  末块、metadata.user_id 紧凑 JSON、目录行解析。
- 新增 `internal/core/promptkit`（四桶排序/前缀分块/缓存贴片）与
  `internal/core/toolchoice`（跨协议 tool_choice 映射）。
- 本地资产 `_internal/platform-assets/zcode_{system,catalog}.json`
  （不入仓）；差分 vs 旧真身全过。

## 2026-12-20 —— 收编旧库录制 golden 样本：五台 100% 逐事件回放门禁

- 新增 `internal/golden`：旧 `scripts/golden.py` 三条重放路径的端口
  （sidecar/Anthropic/orca 分路），挂在生产解析器上。
- 旧录制样本（minimax/orca/qoder/zcode/workbuddy）入 `fixtures/golden/`
  作第一门禁：逐事件全等 100%、尾部 done+usage+「通了」、聚合
  匹配率 ≥95%、无凭据四断言全过。
- 上一轮构造电池降级为静态面兜底，不抢录制样本的主门禁地位。

## 2026-12-20 —— P5 收官 workbuddy：请求面（图像守卫 + 消息映射 + 目录行）

- 新增 `internal/adapters/workbuddy`：client 前缀规则、纯文本模型
  清单、图像三卫（后缀/常规文件/384K 内联上限 + 128MB 轮总额）、
  file: 图内联 data:、28 字段目录行、UUIDv7 头部形；差分 11 组
  全对齐。
- **P5 全量完成**：minimax / orca / qoder / zcode / grok / vibe /
  codearts / workbuddy 八台纯函数面全部落地。

## 2026-12-20 —— P5 第六、七台 vibe + codearts：凭证与签名面

- 新增 `internal/adapters/vibe`：token 过期恢复、PKCE、粘贴回调解析、
  JWT claims、bundle 三包裹解裹、Electron 密文检出、账号字段回填；
  差分 9 组全对齐。
- 新增 `internal/adapters/codearts`：SDK-HMAC-SHA256 请求签名（强尾
  斜杠）+ ES256 DPoP 证明（纯 stdlib，跨语言验签对拍）。
- minimax CatalogRows 行序确定性修复（map 迭代随机 → modelID 排序）。

## 2026-12-20 —— P5 第五台 grok：/responses 体与 SSE 映射（构造电池差分）

- 新增 `internal/adapters/grok`：canonical→/responses 体
  （include_usage 强制、max_output_tokens 拼写、effort 封顶 xhigh）、
  图 input_image 字符串 URL、SSE 事件映射、usage 双 details 桶；
  构造电池 7 组差分全对齐。golden 样本待补录。

## 2026-12-20 —— P5 第四台 zcode：令牌估计 / 消息配对修复 / 事件映射

- 新增 `internal/adapters/zcode`：WorkBuddy 公式估计器、本地图片
  base64 化、Anthropic 消息转换 + 配对修复、工具 64/1024 截断、
  refusal→content_filter、SSE 事件映射（不含 done 聚合）；差分 9 组
  全对齐。

## 2026-12-20 —— P5 第三台 qoder：定制 Base64 / 设备身份 / envelope 与队列信号

- 新增 `internal/adapters/qoder`：定制 Base64（旋转+字母表）、五项稳定
  设备身份、排 key 紧凑 JSON、envelope 行解析、队列拒绝六级下钻、
  OpenAI chunk→canonical 映射；差分 6 组全对齐。

## 2026-12-20 —— P5 第二台 orca：协议层 + 事件主路径（envelope 拆解家族）

- 新增 `internal/orca2api`：envelope 拆解/选择/剥离、占位符判定、
  括号平衡扫描、RenderAnswer ask 去重、token 估计；差分 6 组全对齐。
- 新增 `internal/adapters/orca`：DSML 解析、Claude-tag 过滤器、
  events→canonical 纯文本路径。

## 2026-12-20 —— P5 首台 minimax：原生适配器纯函数面（golden 差分对齐）

- 新增 `internal/adapters/minimax`：目录行展平、canonical→Anthropic
  Messages body、SSE→canonical 事件三纯函数面。
- thinking 开关三态 + forced_on 模型 off 自动升级 adaptive；
  "null" 占位帧滤除；cache 用量加回；工具调用稠密索引映射。
- 旧 venv 差分 5 面逐字段对齐（catalog/body×2/SSE 电池/error）。

## 2026-12-20 —— P4-c：direct sidecar 模式（新网关自己转发）

- 新增 `internal/core/providers`：新网关自有 TOML 装载面
  （models 双形状、默认回填、kiro auto 过滤、api_key_env 间接密钥）。
- 新增 `internal/service`：provider registry + canonical→sidecar→SSE
  直转服务层。
- 增量渲染同源化：缓冲与直播共享 ChatStreamWriter，一处语法守护。
- 引擎分派 `TF_BACKEND`：`go` 走 direct sidecar，否则旧透传不变；
  未设 `TF_PROVIDERS_FILE` 完全不改旧行为。
- 进程级 e2e：valid 三帧回吐 / no-route 流式错误帧 / 坏形 400；
  旧网关持续运行零触碰。

## 2026-12-20 —— P4-b：目录序列化面 + 透传壳 API key 校验面

- 新增 `internal/core/catalogentry`：/v1/models 条目线序序列化
  （6 固定字段 + 19 volunteered 键库），差分 vs 旧 venv 逐字段全对。
- 新增 `internal/core/apikeys`：旧 require_api_key 最小面，含 loopback
  开发模式与 401 信封逐字对齐。
- 透传壳 `TF_API_KEYS`：未设放行旧网关自验，设后坏 token 401 零转发。

## 2026-12-20 —— P4-a 切流透传壳（旧网关不停，校验+镜像直达）

- 新增 `POST /v1/chat/completions` 透传模式：请求体先经 Go 协议解析
  校验（坏请求本地 400/413 短路，不进旧网关），原字节体直达
  `TF_LEGACY_BASE` 旧网关，状态/头/SSE 帧逐字节镜像返回。
- 旧网关全程运行、零触碰；`TF_LEGACY_BASE` 未设则不注册该路由，
  旧客户端直连 8800 行为不变。
- 验证：单元 5 例（保真/短路/超体/502）+ 进程级 e2e 三证
  （valid 透传 200、invalid 本地 400、8800 全程运行）。

## 2026-12-20 —— P3 控制台第四、五片（页面组件 + 外壳侧栏，§7 拆序全部完成）

- 新增 `web/static/pages.js`：18 个页面 render 函数纯移动入档；调度器
  renderBody/renderBodyInner 及全部交互留在主脚本。
- 新增 `web/static/shell.js`：SETTING_SCOPE 常量块 + scopeTag/healthDot/
  navButton/renderSidebar/switchPlatform 五个外壳函数纯移动入档。
- 汇编器七块：util → api → pages → shell → main 五 script 序，作用域不变。
- 五脚本 node --check + 存根 eval 冒烟均过。

## 2026-12-20 —— P3 控制台第三片（数据面 api.js 抽出）

- 新增 `web/static/api.js`：13 个数据面函数（loadMetrics/loadEgress/
  loadTavily/loadLogs/loadRequests/loadActivity/loadUsage/
  ensureUsageAccounts/loadSettings/loadMemoryState/loadInjection/
  loadAgents/loadExternal）纯移动入档，字节守恒自检。
- `web/static/console.js` 对应 13 定义删除。
- 汇编器五块：util → api → main 三 script 顺序，作用域不变。
- 运行时冒烟：存根 eval 验证 fetch 与 load() 真实跨脚本调用。

## 2026-12-20 —— P3 控制台第二片（工具函数抽离 util.js）

- 新增 `web/static/util.js`：esc、fmtNum、fmtSeconds、fmtSpeed、fmtCredit、
  maskKey、signature 七个纯工具函数局部可载。
- `web/static/console.js` 内对应定义删除（行为与旧页一致：函数去重后
  util 函数仍前置可见）。
- 汇编器支持四块：head/body/util/js；util 非空时生成独立 `<script>`，
  在主轴前——页面交互与旧版完全一致。
- 验证：组装结构完整 + 7 函数在 util、console.js 无残留 + node --check
  双脚本。

## 2026-12-20 —— P3 控制台第一片（web/ 恒等拆分 + 汇编器）

- 新增 `web/templates/head.html` + `web/templates/body.html` + `web/static/console.js`：
  旧 `console.html`（8592 行）按三自然块拆分，字节级恒等。
- 新增 `internal/web/assembly`：汇编器——块按 (head, body, js) 读入 + CRLF 包装
  重组，mtime 感知缓存。
- 新增 `/console` 路由：loopback-only，返回重组页。
- 验证：分组 SHA256 vs 旧页恒等；`node --check` JS 可执行；单个路由测试
  （403 守卫 / 页面服务 / 块缺失 503 / 全长相等）。

## 2026-12-20 —— P2 接线收尾：余额停车 + 运行时开关 + 控制面 API

- 新增 `internal/core/balance`：每日额度最小面——缓存读数的停车长度判定
  （过期读数非证据、重置时间戳计、每日重置平台回退次日本地午夜）、
  全链停车进池、无余额 API 的供应商短路。
- 新增 `internal/core/runtimesettings`：运行时开关的最小面——压缩默认值
  （开默认关/摘要模式/70% 触发）、开关文档加载与更新、压缩预算数学
  （200K 天花板 + 输出预留 + 95% 余量，`PolicyFor` 供全链路共享）。
- 扩展 `internal/sidecar`：开关每请求重读（控制面翻转下一请求生效）、
  余额停车接线（`Balances` 源 + `quota_wait` 兜底 + 成功路径遗忘）。
- 新增 `POST|GET /api/console/settings/runtime`：首个控制面端点，
  Loopback-only，JSON 体 + 查询参数合并（查询优先），回报 `{"ok":true,"runtime":…}`。

## 2026-12-19 —— P2 核心链路第七模块（sidecar 转发客户端与压缩/修复/事件纯函数面）

- 新增 `internal/sidecar`：OpenAI 兼容 sidecar 转发客户端——规范请求转
  chat/completions 正文（工具/参数字段全量、推理档按路由声明拼写、历史工具
  调用配对修复）、chunk 翻译成规范事件、SSE 翻译、单请求密钥轮换
  （短 Retry-After 同钥等待、无头 429 轮换、401/403/429 判定、quota 停车、
  冷却池拒绝携带上游原话）、健康探测（外部路由免探测）、非流式总结调用、
  运行时开关（工具名大小写/历史压缩 truncate 模式）应用。
- 新增 `internal/core/workshop`：工具调用配对修复（孤儿结果丢弃、缺失结果
  占位、重复调用号去重、非法工具名替换）、DeepSeek 推理回填、空文本部件守卫。
- 新增 `internal/core/ctxtrim`：mode-A 历史压缩纯函数面（按发布比例估 token、
  逐消息截断加标记、预算收紧循环、保护角色/指令载体/近窗口）。
- 新增 `internal/core/events`：chunk 用量映射、SSE 上游报文提取、HumanWait
  人性化冷却文案、URL 拼接、报文体重置时间戳、池拒绝文案。
- 新增 `internal/core/events`，已包含「真转发」端到端验证：本地 httptest
  上游 + 生产 `HTTPTransport` 完整链路（英文正文契约不变）。

## 2026-12-19 —— P2 核心链路第六模块第三批（共享流帧与桥进程管理）

- 新增 `internal/core/stream`：AWS eventstream 二进制帧解析 + SSE 记录解析，
  供全部原生适配器共用。
- 新增 `internal/bridgeproc`：转换器桥进程管理——启动窗口轮询、端口占用拒绝、
  失败退避调度、超时残留清理、整体停启与状态钩子。至此规划六模块全部落地。

## 2026-12-19 —— P2 核心链路第六模块第二批（trae 原生适配器）

- 新增 `internal/adapters/trae`：Trae 原生协议纯函数面——协议常量/目录行映射/
  设备身份/AES-256-GCM 载荷加密/请求头/对话压平（压缩预算）/工具调用累积/
  排队帧/用量映射（缓存读写分流）/SSE 事件翻译/账号加载。
- 契约扩展（纯增量）：`contracts.Usage` 增加缓存读写与用量集群字段。
- 行为比对旧网关逐字段一致。

## 2026-12-19 —— P2 核心链路第六模块第一批（kiro 原生适配器）

- 新增 `internal/adapters/kiro`：Kiro 原生协议纯函数面——账号模型与令牌文件加载、
  ARN/JWT 解析、模型目录行映射（上游字段名保留）、请求头合成、
  generateAssistantResponse 请求体构建（会话/历史/系统提示/工具循环全形状）。
  行为比对旧网关逐字段一致。

## 2026-12-19 —— P2 核心链路第五模块（订阅与转换器桥）

- 新增 `internal/core/subscription`：订阅行解析（URL/base64/分享链接/直连），
  Clash/Mihomo YAML 读取，不可直拨节点报告为「需本地转换器」。
- 新增 `internal/core/bridge`：把需转换的订阅节点转成单端口 fallback 组配置——
  分享链接/Clash 行转换、节点命名去重、prefer/include/native_only 过滤、
  mihomo 配置渲染、每槽控制器密钥。行为比对旧网关逐字段一致。

## 2026-12-19 —— P2 核心链路第四模块（出口隔离）

- 新增 `internal/core/egress`：按账号出口隔离——插槽校验/凭证脱敏/
  注册与解析（未知或停用插槽拒绝而非回退直连）/插槽绑定原子写/
  运行时插槽持久化。行为比对旧网关参照一致。

## 2026-12-19 —— P2 核心链路第三模块（调度层）

- 新增 `internal/core/scheduler`：租约、滑动窗口限流、会话亲和、
  冷却策略与平台级冷却门、账号评分与池选择（最少负载优先 + 最久未用平局）。
- 新增 `internal/core/keypool`：多凭证池、熔断器、配额头/重置时间解析、
  冷却状态持久化。
- 行为比对旧网关：keypool 32 步操作序列、调度策略与评分表逐字段一致。

## 2026-12-19 —— P2 核心链路第二模块（错误分类）

- 新增 `internal/core/classify`：上游故障分类（八大类别 + 行动决策），
  表驱动平台业务码（qoder/trae/zcode/workbuddy/kiro/minimax/grok/orca），
  带事件流/配额/排队/风控等哨兵规则；行为比对旧网关 171 组判决全一致。

## 2026-12-19 —— P2 核心链路首模块（协议解析 + SSE 渲染）

- 新增 `internal/core/contracts`：统一中间表示（请求/事件/工具调用/用量）。
- 新增 `internal/core/protocol`：三协议入口解析（OpenAI chat、Anthropic messages、OpenAI responses），含会话键与 OrcaTerm 工具回退。
- 新增 `internal/core/render`：流式 SSE 渲染（三协议）+ 非流式响应，行为与旧网关 golden 样本逐帧一致。

## 2026-12-19 —— 语言面收口：工具全部 Go 化

- 三个工具脚本由 Python 重写为 Go（零第三方依赖、行为一致）：
  `tools/p0/contract`（契约快照门禁：`--check` 漂移红 / `--write` 重渲染 / `--verify-sanity` 不变量）、
  `tools/p0/ensuretools`（Go 工具链自检）、`tools/p1/probemock`（旧网关 Mock 开关连通探测）。
- 契约快照重新生成（写发工具头部与行尾规范化）；CI 由 Python 运行切换为 Go 运行，
  Go 版本固定 `1.27.x`。
- 仓库语言面确认：核心服务与全部工具均为 Go。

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