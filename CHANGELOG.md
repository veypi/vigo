# Changelog

版本以 git tag（`vX.Y.Z`）为准，遵循 SemVer。本文只记录已完成变更，未来计划写入
[docs/development/todo.md](docs/development/todo.md)。v0.8.2 之前的历史见 git 记录。

## v0.9.2 — 2026-12-27

- **static 缓存策略与 304 缓存头**：新增 `WithCacheControlFunc`（按请求选择 Cache-Control，返回空回退 `WithCacheControl` 默认）与 `WithSPACacheControl`（SPA 壳响应独立策略，含解析到壳的目录请求）；`read` 与 `serveSPA` 在条件请求判断前写入缓存头，304 响应与普通响应一样带 `Cache-Control` 与 `ETag`，HEAD 与 GET 一致。

## v0.9.1 — 2026-12-19

- **修复 `MountHandler` 前缀误判**：自动按 path remainder 推导挂载前缀仅限 router 根部的命名 catch-all；普通 `{path}` 与带静态前缀的 catch-all 回退 router mount prefix，不再多剥一层。请求上下文记录实际匹配节点，补两种回归及 shared router 覆盖。

## v0.9.0 — 2026-12-17

- **删除 `contrib/ufs`（破坏性）**：整个包（11 个文件：FS/File 签名、Local 存储、原子写与条件写、用户文件 HTTP、MultiFS、搜索）已删除，不留 alias 或兼容包装。能力归属：可写持久化文件服务 → `github.com/veypi/vfs`（`vfs.FS` + `vfs.NewHTTPHandler` + `vfs.NewSearcher`）；只读静态资源 → 本仓 `static` 包；路径权限与配额 → 调用方的 FS 装饰层。`contrib/doc` 已改用 `static`。

- **标准 `http.Handler` 路由 adapter**：`vigo.Handler(h)` 把标准 handler 挂进 vigo 路由——经 `X` 写出，`WroteHeader`/`StatusCode` 对 after 中间件保持准确；`X` 新增 `Unwrap()`，`http.ResponseController` 可触达底层 writer 的可选能力。`vigo.MountHandler(router, h)` 让 handler 看到相对 `router.String()` 挂载点的路径（挂载前缀在 `Extend` 之后才确定，按请求剥离，等价于动态的 `http.StripPrefix`）。
- **新增 `static` 包（只读静态资源）**：输入标准 `fs.FS`，返回标准 `http.Handler`——GET/HEAD/OPTIONS（Range、条件请求）、内容寻址 ETag（零 mtime 文件用内容哈希，可经 `WithETagCache` 按 fs 路径注入）、SPA 回退（`WithSPA`）、目录 JSON 列表（`WithMaxDepth`，默认禁止）、可选搜索（`WithSearch` + `Search`/`SearchDepth`）与只读 `NewMultiFS`（先命中者胜，目录不合并）。路径不做静默归一，非法路径 400；搜索根不存在/无权限返回 404/403，不再静默返回空结果。`contrib/doc` 已改用本包。

## 0.8.6 — 2026-12-16

- **分层配置 overlay**：`flags.ApplyCfg` 在现有配置上只覆盖文件中显式出现的字段，不重新套默认值；用于「默认值 → 全局配置 → 服务器配置 → 环境变量与命令行」链路，避免第二层配置把第一层值重置。新增嵌套结构、显式零值与未列字段保持不变的回归测试。

## 0.8.5 — 2026-12-11

- **公开错误文案与内部原因分离**：`Error.Message` 只承载允许公开的内容，`WithError` 保存的内部 cause 仅进入日志和 `Unwrap` 错误链；删除 `Error.Public()` 及按 4xx/5xx 推断公开策略。普通 JSON、OpenAI/Anthropic 与 UFS 响应器只输出 `Message`，业务需要公开说明时显式使用 `WithString` / `WithMessage`，未分类错误固定 500 并记录内部原因，避免 SQL、驱动错误和内部标识泄露。

## 0.8.4 — 2026-11-30

- **ufs.Search 内存护栏（2026-11-28 plusco 设备 pod OOM 复盘后的收口）**：grep 模式原先对每个
  候选文件整读、二进制判定又排在读完之后——一台 179GB / 164 万文件的机器上，单个 4GB swapfile
  就能申请 4GB 堆；堆目标棘轮后不回落（byte slice 近无指针，GC 扫描近乎 O(1)，表现为"静默卡死"）。
  现改为：整读上限 `grepReadLimit` 8MB（与 fsx/vcore 的 streamThreshold 同口径），超限走
  `grepFileStream`（先嗅探前 512 字节判文本，是文本才流式按行扫），二进制判定挪到整读之前；
  走查加两条帽——`searchMaxFiles` 20000（超出 `fs.SkipAll` 停止走查）、`searchDefaultDepth` 32
  （`SearchDepth` 的 `maxDepth ≤ 0` 取此值，**不再表示"不限深度"**——全盘 walk 会把候选列表与
  耗时一起放大到不可控）。三者都是内存护栏，不改变命中语义（limit 截断口径不变）。
  实测：本机 2GB 目录堆峰值 2150MB → 3.7MB；plusco 真机 4GB swapfile → 0.0MB；1.73GB mysql
  .ibd → 1.2MB；/tmp 真实目录（含 500MB 级 pip 缓存）→ 17.9MB / 1.4 秒。新增
  `contrib/ufs/search_limits_test.go`（流式命中 / 大二进制跳过 / 深度帽 / 文件数帽 4 例）。

## 0.8.3 — 2026-11-07

- **ufs 内容哈希条件写入（`X-FS-Expected-Hash`）**：`FS` 增加可选接口 `ContentHashWriter`
  （`WriteFileIfHash`），HTTP `PUT` 带 `X-FS-Expected-Hash: sha256:<64 位小写十六进制>` 时
  先校验当前内容哈希再原子替换：哈希不符返回 412 `file_hash_conflict`，格式非法返回 400
  `invalid_file_hash`。`localFS` 同一路径的写/重命名/删除串行化（引用计数路径锁），避免
  「校验后、提交前」被另一次写入插入；`embedFS` 的 ETag 改用纳秒 mtime + size，仅作 HTTP
  缓存校验，与内容哈希条件写无关。测试：`contrib/ufs`（含并发条件写只有一个获胜、锁不泄漏）。

## 0.8.2 — 2026-10-27

### 文档

- 统一文档架构（无代码变更）：`agents.md` → `AGENTS.md`；`docs.md` →
  `docs/reference/doc-protocol.md`；`docs/design.md` → `docs/architecture/overview.md`；
  `docs/TODO.md` → `docs/development/todo.md`；新增 [docs/index.md](docs/index.md)
  文档地图与本 CHANGELOG，README 增加文档入口。
