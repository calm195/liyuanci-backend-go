# 后端配置与启动说明

## 唯一配置入口

应用只维护 `configs/common.yaml` 和环境覆盖文件。开发指定 `configs/development.yaml`，生产指定 `configs/production.yaml`；实际覆盖文件被 Git 忽略，仓库提供对应 `.example.yaml`。所有 CLI 的 `-config` 都指向环境覆盖，公共文件固定为它旁边的 `common.yaml`。

Go进程通过 `config.Load` 一次读取统一配置快照，装配时只投影和校验，不按运行模式重复读文件。加载器通过独立的 Viper 实例读取、合并并映射到结构体；不绑定环境变量、命令行配置值或文件热更新。使用 `UnmarshalExact` 拒绝未知字段，关闭弱类型转换，单独处理带单位时长和 Base64 密钥。业务代码不直接导入 go-yaml；它仅作为 Viper 的间接依赖保留。应用不会回写源 YAML，原注释和私有值保持不变。

顺序为公共值 → 环境值。嵌套映射递归合并；标量、数组整体替换；空字符串可显式清空可选字段；`null`、重复键（包括大小写重复）、YAML 别名/合并、多文档、未知字段均拒绝。旧环境变量、JSON 配置、分角色 DSN、MQ 与文件秘密入口不再有效。输入不会展开 `$VARIABLE`，口令中的字符按原值读取。

应用只配置一个顶层 `masterkey`，填写32字节密码学随机值的 Base64。Viper读取后，程序通过 Go 标准库 HKDF-SHA256，按固定版本、环境和用途派生会话、加密、检索、回执等子密钥；派生值只在内存中使用，不写回 YAML。所有 API/worker 使用同一环境及主密钥，重启保持一致。旧 `sessionkey`、`wrapkey`、`receiptkey` 等字段已删除，继续填写会被严格校验拒绝。

`masterkey` 只管理应用自身密钥；数据库/Redis密码、微信 AppSecret、后台初始化口令、可选外部对象服务令牌仍按服务要求填写。密钥管理和身份摘要均在本机执行，不再配置远端KMS引用；旧keyrefs/recoverykeyrefs/lookupkeyrefs字段会被拒绝。不同环境应使用不同主密钥；单主密钥泄漏会影响该环境的全部应用用途。主密钥、环境名和派生用途标签一旦用于持久数据，不能直接修改，否则旧密文、会话和签名不再兼容。已有数据切换必须先设计迁移；普通启动不会生成主密钥或迁移密文。

时长必须有单位，如 `5s`、`1m`、`168h`。所有相对资源/数据路径均相对于配置文件所在目录。

## 字段分组

| 配置块 | 用途 |
| --- | --- |
| `masterkey` | 唯一应用主密钥；公共配置和模板留空，实际值仅保存在私有环境覆盖 |
| `environment` / `mode` | 环境及装配模式；生产业务使用 `business`，开发业务使用 `development`；本地对象/扫描仅供显式隔离集成 |
| `server` / `log` | HTTP 地址、读写/退出期限及日志级别 |
| `database` | 主机、端口、库名、账号、口令、TLS、时区和连接超时，以及 `maxopen` / `maxidle` / `maxlifetime` 预算 |
| `redis` | 地址、ACL 用户、内联原口令、逻辑库；生产必须鉴权 |
| `content` | 公开内容读限流、后台导出限流、Redis 候选缓存及可信代理 |
| `bootstrap` | 首个后台登录名与词库数据路径，仅显式初始化使用 |
| `worker` | 默认职责 `kind`；`-kind` 选择执行哪种进程动作，内容审核策略不再提供切换项 |
| `whispers` | 开发悄悄鲤适配；`localtest: true` 只在开发允许；生产使用下行配置 |
| `business` | 开发与正式环境共用的微信、后台口令、上传约束及会话期限；密钥统一由顶层派生 |
| `business.runtime` | 共享事务、腾讯云对象服务、资源文件、删除账本与隔离集成本地对象目录 |
| `business.runtime.tasks` | 扫描间隔、整次任务期限、消费者短事务和分析预算 |

详细中文注释直接写在 [common.yaml](configs/common.yaml)、[开发覆盖模板](configs/development.example.yaml) 和 [生产覆盖模板](configs/production.example.yaml)。`wordlists.yaml` 和 `resources.yaml` 是词库、公开资料数据，不是另一套应用参数。

开发与生产共用 `business` / `business.runtime` 字段，已删除独立 `development:` 配置块和 `internal/config/development.go`。旧文件须将后台口令、微信凭据移至 `business`，账本、对象目录移至 `business.runtime`，关怀资料统一放入 `resourcesfile` 指向的版本化资源文件；旧块即使为空也会被拒绝。`mode: development` 仍选择开发适配器，其 `development/*` 密钥派生标签保持不变；配置字段归组不要求清空数据或更换主密钥。

## 社区运营配置和回退

`business.eventexternaldomains` 填写与微信平台业务域名配置一致的主机名，例如已批准的征集站点。外部活动只接受这些主机名下的 HTTPS 地址，按钮点击时重新检查当前渠道和域名。轮播继续由运营选择已核准素材、公众号正式文章、公众号原始 ID 或已发布活动。

`business.pauseeventsubmissions` 为 true 时暂停受理新增站内稿件，已有投稿仍可按原幂等键核实、从“我的投稿”回读及由运营更正。

悄悄话启用后，完全匿名的帖子、暖评和回复固定显示「小鲤鱼」加六位字母数字混合码。同一账号跨帖沿用同一码。API 首次启动会在删除账本旁自动创建权限为 `0700` 的 `anonymous-codes` 目录，校验后为存量账号补码。新账号在登录时分配。无需单独配置，升级时同步替换 `common.yaml`，从私有覆盖中移除已废弃的固定署名开关。未声明跨帖署名能力的旧包提交完全匿名内容时会收到升级提示。

独立保全匿名码占用清册、最新摘要和已展示水位，不能随业务库回滚。注销会解除账号关联，保留码值占用。数据库恢复后先续回存续账号映射并重放注销，再校验水位。已有旧格式码值文件或非空旧版清册的环境，升级前须根据独立保存的完整占用记录核对历史码值，将按 ASCII 升序排列的唯一原码用换行连接（末尾无换行），其 SHA-256 十六进制摘要写入目录内的 `.legacy-verified.sha256`。若清册缺失、旧摘要与清册不符或已展示水位领先数据库，服务拒绝启动，须恢复经核实的记录。

## 任务盒应急暂停

在环境覆盖 YAML 的 `business.taskbox` 下按需设置以下布尔项。省略时均为 `false`。修改后重启对应进程的全部实例，恢复时将该项设回 `false` 并再次重启。正常停收使用后台期次开关。

| 配置项 | 进程 | 设为 `true` 的效果 |
| --- | --- | --- |
| `pausereads` | API | 从混合列表、收藏、历史、通知和未读统计中移除任务盒。专属接口含图片、审核和写入一并返回 503，避免操作结果泄露内容。 |
| `pausewrites` | API 与 content 工作进程 | 暂停任务盒心愿创建、改稿、送审、手动和自动发布、投递、反馈、图片上传和讨论。仍可读取、核实原键、撤回、举报及执行运营处置。 |
| `pausetasks` | API | 暂停投递与任务改稿，保留原键核实和撤回。 |
| `pauseowners` | API 与 content 工作进程 | 暂停发起占位、送审、手动或自动发布和旧盒恢复。已审通过的稿件不自动补发，恢复后由本人确认。 |
| `pauseprivatereads` | API | 暂停本人私稿查看及私稿编辑，已提交回执与主动撤回仍可用。 |
| `pauseprivatewrites` | API | 暂停封存期私稿编辑，保留本人读取、原键核实与撤回。 |
| `pausepreviews` | API | 隐藏封存期卡面、类别预览及翻页信息，保留公开任务合计与原开盒时刻。 |
| `pausefeedback` | API | 仅暂停新增完成反馈和反馈图片上传。 |
| `pausenotices` | content 工作进程 | 暂停新增开盒提醒的扫描，已投递提醒仍可查看。恢复后按原开盒时刻和当前权限补发，按任务和接收人去重。 |

多个开关同时生效时须解除所有相关暂停项。读取隔离不调整任务公开时间或提醒队列，若还需停止后台生成提醒，请同时设置 `pausenotices`。恢复后核对心愿与任务可见性、旧端过滤及未读数，再确认未出现重复提醒。开关不会清空数据、改期或撤销已受理的审核。

## 内容接口限流与预热

`content.readlimit` 默认每个主体每分钟 120 次，覆盖心愿、还愿、悄悄话的公开列表和详情，以及热点榜单。`content.exportlimit` 默认每分钟 12 次，后台两种导出共享独立额度。`content.window` 可调整时间窗口。Redis 短时不可用时公开读继续查询数据库，后台导出暂时返回 503。超限返回 429 和 `Retry-After`。

限流按有效会话所属账号分桶，匿名请求用来源 IP。默认只信任直连地址。经反向代理部署时，在环境覆盖的 `content.trustedproxies` 列出实际连接 API 的代理 IP 或 CIDR，代理须清理来自客户端的伪造转发头。

`content.cachettl` 默认 45 秒。API 启动后异步预热，周期补齐热点与默认公开列表的排序候选。Redis 只存定位与排序字段，正文、评论、匿名身份和可见性仍以 PostgreSQL 当前状态为准。

## 列表、审核及只读观测

先应用 [任务盒重试列迁移](internal/migration/sql/0078_screen_retry.up.sql)，再切换依赖这些列的 API 和内容进程。缺列时就绪或启动检查拒绝放行。普通启动不执行迁移。回切本版开关保留表结构、重试和回执，旧制品忽略退避状态，回切旧制品前必须先停相应扫描并核对异常项。

按原 YAML 层级覆盖下列字段。每次只调整一个职责，重启对应进程并核对完成日志和积压。配置示例只列出字段位置，合并时保留同层原有项目。

| YAML 路径 | 公共值 | 作用 |
| --- | --- | --- |
| `business.runtime.tasks.observequeues` | `false` | 选定一台内容进程每 15 秒按数据库时钟采样，超时 2 秒。多副本只在一台的私有 YAML 开启 |
| `business.runtime.tasks.reviewbatch`、`boxbatch` | 各 `1` | 普通审核、任务盒筛查分别控制。`0` 或 `1` 每轮单条，`2–64` 连续串行，本机对照用 `8`。单批 250 ms 后不再启动下一条，达限让出最多 20 ms。未推进或失败仍等原扫描间隔 |
| `content.batchwishes`、`content.batchstories` | 各 `false` | 依次控制公开心愿及故事列表 |
| `content.batchapplications`、`content.batchown` | 各 `false` | 依次控制本人申请列表及本人心愿列表 |
| `content.batchwhispers` | `false` | 只控制公开悄悄话列表 |

**故障处置**　`queue_stats` 按 `Kind` 区分职责，`Due` 是可领取量，`Expired` 是过期租约，不能再与到期数相加。`Future`、`Leased`、`Waiting` 和 `Attention` 单列。`Oldest` 是按到期时刻及租约计算的秒数，`Age` 是到期记录中最老记录自创建以来的秒数。父屏障刚释放等时刻未持久化，结合下一次采样确认。`queue_error` 表示缺测。普通与树洞关怀分别按 `content_care`、`whisper_care` 统计，年龄起算于案件检测时刻。清理按 `delete_范围_阶段` 统计，`attention` 阶段仍按到期时间参与领取，另按账号与证据职责告警。先查 `process_stats` 的连接等待增量、内存和磁盘，再对照 `scan_result`、审核状态和消费回执。`http_request_completed` 用 `request_id` 和响应头 `X-Request-ID` 对应，`duration_us` 包含能力解析和最终写出。`candidate_cache` 报告命中、未命中、绕过、失效或异常，`content_rate` 单列限流。

任务盒退避沿用 `business.runtime.tasks.consumer` 的重试延迟和次数。`screen_attention` 表示当前待审稿载荷校验未通过且达到上限。旧稿成功、改稿或撤回会清空对应重试元数据。出现多条解包失败先恢复共享密钥依赖，不要逐条重置。经授权恢复原始载荷后，审核岗位或超级管理员的内部 `BoxWrite` 命令 `retry_screen` 校验当前操作版本、正文代次、可解密性、原因及幂等键，在事务内记录加密审计并重新排队。没有新增公网接口或后台按钮。不得直接修改为通过、将隔离稿转为普通稿或通过替换正文绕过重审。

**本地告警**　把同一环境的实时 Zap JSON 行输入 `python3 -B scripts/monitor.py`，保留标准输出供宿主采集。脚本只识别已接入日志流的服务，按收到事件的单调时钟工作。心跳缺失 90 秒、连续两次队列或连接池采样失败、采集流中断、处理失败、积压无推进、异常待办及门禁失败分别告警。列表按单调时钟整秒分桶，每分钟对最近 300 个秒桶复核一次。至少 100 条、连续两次超过 5% 的请求慢于 100 ms 或失败时预警，等价于最近秩 P95 超限。缺测不能解除告警。连续两次正常后输出恢复。每 30 秒按扫描职责输出结果计数、耗时合计及距上次推进时间。未接入外部通知，日志流整体断开或脚本退出需由宿主另行监测。

## 候选、存储和发布前检查

以下选项仅在环境覆盖 YAML 中按职责逐项试用。改动后重启对应进程，配置恢复到表中默认值即可回切。上线前仍需按原流程完成数据库、权限、备份及停机检查。

| 路径 | 默认 | 影响范围及回切 |
| --- | --- | --- |
| `content.wishcandidates` | `false` | 完整 API、开发组合及内容 worker 配套启用。按环境和三种客户端能力隔离心愿时间序首页的候选。先启用失效通知，再切读。回切时先停新读，保留通知至少一个 TTL，禁止清库 |
| `business.runtime.tasks.boxrulecache` | `false` | 内容 worker 复用四个生效版本的匹配器，发布或回滚后重新装载。缺少生效版本时停止该次筛查，排查共享依赖 |
| `database.reuseapipool` | `false` | 仅完整业务 API 跳过宿主重复数据库池。保留业务就绪与 Redis 探活。关闭前重新核算额外池的连接预算 |
| `business.runtime.tasks.journalsnapshot` | `false` | 完整核验时复用加密快照，代次变化最多重试一轮。追加、确认、重放和文件格式不变。不能证明副本最新时保持隔离 |
| `content.batchboxreviews` | `false` | 后台任务盒复核总数及列表一起切换。题面失效时从完整资格集合重新定位页面 |
| `content.batchadminsearch` | `false` | 只在后台心愿关键词搜索时按批次加载公开资格，不更改原搜索谓词 |
| `content.imageworkers` | `1` | 心愿和悄悄话共用，允许 1 或 2。攻略使用单独预算。双名额需要先验证内存余量和混合流量 |

心愿周榜保持实时查询且不再预热。启动预热在四分之一个 TTL 内错开，随后每半个 TTL 刷新。`candidate_group` 仅记录 `time-legacy`、`time-box`、`time-box-v2` 或空值。只对有分组的前台请求统计 `candidate_cache=hit`。缓存损坏、错误或超时按原授权回源。公开候选变化时按代次和读取时的旧值原子回填，个人屏蔽不会覆盖共享候选或延长其有效期。异步审核失效通知失败时其他进程可能持续收到旧候选，最长受原 TTL 约束。发布后必须立即可见的入口保持关闭。

按同一个 PostgreSQL 实例汇总唯一连接池，包括滚动发布重叠。离线示例 `python3 -B scripts/pool_budget.py --limit 100 --reserve 12 --other 8 --pool api:2:1:10 --pool card:1:0:10 --pool content:1:0:10 --pool whispers:1:0:10 --pool account:1:0:10 --pool evidence:1:0:10`。每项依次是职责、常驻副本、额外重叠副本和每池最大连接数。示例按复用模式恰好用满，未复用时另加 `--pool host:2:1:10` 将超限。其他应用、备份和迁移一并纳入 `--other`。退出码 1 表示超预算，2 表示输入无效。结合 `process_stats` 的实际占用、等待增量和连接拒绝率判断。

删除主账本硬上限仍为 32 MiB。监控读取账号进程的 `journal_bytes`，60%、80%、90% 分级告警。连续八个日样本覆盖七天，净增长为正时按 30 天、14 天提前告警。`journal_state` 区分未配置、缺失、状态异常和非空普通文件，`present` 只表示文件存在，不证明内容有效。缺测中断连续恢复计数，趋势告警需重新取得完整日样本后复核。结合 `manifest_stats`、账本目录的 `host.journal_available_bytes`、`journal_access` 和 `recovery_gate` 复核。写入或恢复失败时保留门禁，禁止截断账本或删除历史清单。

- `bin/migrate -config <私有覆盖文件> preflight` 以 15 秒只读事务检查目标库名、身份、迁移技术锁、恢复库、账本及支持版本的字段。同时核对技术账本所有权与 0077 升 0078 所需的任务盒表所有权。0078 重试列的类型、可空性、默认值、生成列和标识列属性由迁移及 API、筛查进程启动共同检查。输出包含制品和目录 SHA-256。退出 0 时仍要区分 `initialize`、`upgrade`、`current`。退出 2 表示阻断，3 表示未完成。`columns_checked=false` 时另核对对应历史版本。该命令不验证真实备份、执行全部 DDL 所需权限或迁移耗时。
- 升级须另行授权，核对同一制品与目标、备份、锁影响、权限及初始化步骤后才可操作。`up` 前可传 `-expect-version 77` 让原技术锁内再次核对起始版本，0 仅用于无业务对象的初始化。显式传入负数或在其他操作传入预期版本均拒绝执行。预检不会触发升级或降级。回切先恢复旧行为，保留 0078 的重试记录。
- `bin/migrate -config <私有覆盖文件> inventory-storage` 在限时只读快照内输出五类图片的聚合。`total_relation_bytes` 已含表、大字段及索引。有效载荷、对象引用和回退 PNG 分开解读，不将引用当作 COS 实际字节。用同条件相隔 30 日的两次采样计算净变化。原 `inventory-images` 继续用于受控环境的逐对象核验。
- `go test ./internal/app -run '^TestPackageBoundaries$' -count=1 -v` 按生产文件列出依赖和数据访问调用点。`access` 只表明存在同名调用，需人工核实具体接收者、事务及授权。

## 后台账号口令

在私有环境 YAML 的 `business` 下配置两个至少 12 字符的独立单行口令：

- `adminpassword` 用于首次显式初始化超级管理员，也是词库初始化脚本登录该账号时读取的口令。
- `admincreatepassword` 用于此后通过后台账号管理创建的账号，包括在页面新建的超级管理员。

升级时保留现有 `adminpassword`，添加 `admincreatepassword` 后执行 `make check-config CONFIG=配置路径`。重启 API 后，新创建的后台账号使用新字段。已有账号的密码变更通过后台改密入口完成。

## 配置项清理与层级

共享运行结构使用 `config.Runtime`，公开资料结构使用 `config.Resources`；应用装配使用 `RuntimeSettings`，不再以树洞名称表示完整业务共用参数。资源文件读取位于 `internal/config/resources.go`，运行预算与校验位于 `internal/config/runtime.go`。

| 原字段 | 当前字段或处理 |
| --- | --- |
| `runtime.catalogfile` | `runtime.resourcesfile`，承载字典、援助目录和关怀资料 |
| `runtime.worker.consumer` | `runtime.tasks.consumer`，仅控制短事务和重试 |
| `runtime.worker.analysistimeout` | `runtime.tasks.analysistimeout` |
| `runtime.interval` | `runtime.tasks.scaninterval` |
| `runtime.operationtimeout` | `runtime.tasks.operationtimeout`，须覆盖分析与前后两次事务 |
| `runtime.gatewayurl/gatewaytoken/gatewayca/providerversion` | 删除，正式对象服务统一腾讯云COS/CI |
| `runtime.contact` / `runtime.care` | 删除，关怀资料只从版本化资源文件读取，不再用一个联系方式生成资料 |
| `worker.contentanalyzer` | 删除，内容策略固定为词库筛选及命中/重审时交人工 |

此表的 `runtime` 同时适用于 `business.runtime` 和开发独立 `whispers` 块；旧字段即使为空也拒绝，不设置兼容别名。各环境私有文件须按当前字段核对，不能从文档推断已完成迁移；迁移不得改变主密钥、凭据与原有用途派生标签。`runtime.enabled` **只控制树洞与胶囊模块**，不关闭其他业务、对象服务或持久任务；`redis.enabled` 与 `tencent.enabled` 分别控制对应客户端。开发与生产示例均显式启用Redis，避免继承公共配置的关闭值。

## 数据库分项配置与权限

每个环境只有一组 `database` 字段，程序验证后在内存中生成唯一连接，API、任务、显式迁移/初始化使用同一个数据库账号。旧 `database.dsn` 字段不再接受；业务模块不能单独配置连接串。应用运行账号必须是专用业务库账号，不能拥有超级用户、BYPASSRLS、建库、建角色或复制权限。它拥有本库对象，以便显式迁移可以使用同一条连接。

学生与后台分域、普通审核/危机/超管岗位、本人归属、版本与幂等规则由业务服务检查；复用连接池不会跳过账号及会话授权。数据库锁函数保留事务内的当前状态复核。运行迁移只配置当前单账号权限，不创建岗位数据库角色；受限角色矩阵只位于隔离测试夹具，不进入运行制品。

```yaml
# 仅在私有环境文件填写实际值，不把示例当作可用口令。
database:
  driver: postgres
  host: 127.0.0.1          # 单个主机名或IP；IPv6不加方括号，不含端口
  port: 5432               # 1至65535的整数
  name: liyuanci           # 已创建的专用业务库
  user: liyuanci           # 拥有本库对象的普通账号
  password: '填写原口令'   # 原值填写，不做DSN/URL转义；YAML单引号用两个单引号表示
  sslmode: disable         # 本机开发；生产跨主机建议verify-full
  timezone: UTC            # 数据库会话时区，也可填Asia/Shanghai
  connecttimeout: 5s       # 1s至60s的整秒时长
  maxopen: 10              # 连接池上限，1至100
  maxidle: 2               # 空闲连接上限，0至maxopen
  maxlifetime: 30m         # 正的连接复用寿命
```

公共配置提供5432、UTC、5s及池预算；私有覆盖填写主机、库名、账号和非空口令。端口必须是整数，时长必须带单位。程序统一转义空格、单引号、反斜杠等字符，原口令不应自行做连接串转义。旧私有开发DSN已拆分，口令和主密钥保持原值。

`sslmode` 支持 `disable`、`allow`、`prefer`、`require`、`verify-ca`、`verify-full`。`allow/prefer` 可回退明文，`require` 仅加密，`verify-ca` 校验证书链，`verify-full` 还校验主机名；验证使用系统信任根，不从用户目录加载证书或口令文件。生产模板默认 `verify-full`，实际主机名须与证书匹配。删除恢复不再要求日志库 DSN，而使用独立的加密文件账本；保留历史恢复密钥和全部删除意图。旧日志库已有记录时，须先将意图转入账本并核对，不能用空账本冒充迁移完成；本次未连接或迁移生产日志库。

## 进程与动作

| 入口 | 行为 |
| --- | --- |
| `server` | 按模式装配 API；`-check-config` 离线验证，`-check` 验证依赖 |
| `worker -kind …` | 统一 `card/content/whispers/account/evidence` 五类任务，按YAML模式选择适配器；`-kind` 省略时读取 `worker.kind` |
| `init` | 显式初始化后台账号、检索引用与内置词库基线；`-check-config` 离线检查；普通启动不会调用 |
| `migrate … up` | 同一事务内执行版本 SQL、字段检查和应用账号权限；`permissions` 只重放权限，`opaque-blocks` 显式切换屏蔽策略 |

`make build` 仅构建当前四个入口；既有构建目录中的旧 worker 和初始化二进制需手动清理，已有服务管理配置须改为 `worker -kind …` 或 `init`。

所有命令默认 `-config configs/development.yaml`，接收 SIGINT/SIGTERM 并在失败时返回非零状态。`server` 与 `worker` 支持 `-check-config`（离线）和 `-check`（装配依赖，不监听/消费）；`worker -kind account/evidence -recover` 仅执行删除恢复，未完成则失败退出。这三种运行模式互斥；未知职责、额外位置参数和不支持的参数均被拒绝。`init` 仅支持离线检查，`migrate` 必须指定一个操作。迁移和初始化仍为显式动作。

脚本对应参数为 `--check-config`、`--check`、`--recover`，例如：

```sh
python3 scripts/manage.py worker --kind content --check-config
python3 scripts/manage.py worker --kind account --recover
python3 scripts/manage.py init --check-config
```

常用命令由 Make 转交 `scripts/manage.py`，始终传入同一配置文件，不生成每个进程的副本：

```sh
make build
make configure                              # 已有私有文件时拒绝覆盖
# 填写私有YAML后执行：
make check-config
make migrate
make init
make run
make worker KIND=content                    # 另一个终端
make wordlists                              # API运行时显式发布词库
```

生产设置 `CONFIG=configs/production.yaml`。按需将同样命令交给宿主服务管理器，服务退出使用 SIGTERM；普通停止只结束选中的 Go 进程。完整首次启动与恢复顺序见 [开发者指南](DEVELOPER_GUIDE.md#5-完整生产装配与上线流程)。

## 验证边界

`make integration` 使用本轮临时原生PG/Redis，默认执行 42 类专项、87 个必需顶层用例，覆盖单账号完整业务、岗位权限、持久任务、删除和重启恢复；微信与供应商使用合成适配。普通 `make check` 不能替代显式集成，目标机启停、真实供应商、手机、容量、灾备和正式告警须分别验收。

`make integration INTEGRATION_SUITE=review_perf`、`queue_perf` 和 `list_perf` 可单独复测。另行执行 `telemetry_perf` 的三轮开销对照、`review_soak` 的 30 分钟持续送审与 5 分钟暂停恢复、`task_box_clients` 的客户端联调，以及 `python3 -B scripts/integration.py --suite preview_shutdown --preview-nginx 本机二进制绝对路径` 的代理停机演练。独立运行计时组，竞态检测结果不用于耗时判定。

历史环境清理与部署记录见[后端现状](../docs/development/backend/README.md)。当前操作前核对私有配置、数据库版本、主密钥和删除账本，不把历史清空开发库或删除旧资源的授权当作本次授权；配置检查不会创建数据库、重置数据或更换密钥。

## 配置与业务的代码边界

`internal/config`维护YAML数据结构、字段约束和稳定密钥派生，不导入业务服务。`internal/app/config.go`将资源资料转换为领域快照，命令和任务预算也在装配时显式转换；资料的可选值与空数组含义不变。目录重构不调整任何配置字段、配置路径或密钥用途标签，当前配置已移除远端密钥引用字段；有此字段的私有YAML须显式移除，不在普通启动中回写。

配置错误由config自身定义，不携带原始秘密；HTTP错误仍由业务与处理器边界映射。`securedata`维护隐私回执和安全用途的兼容派生，固定向量防止实现搬移导致历史数据静默换钥。

## SQL 结构维护

现有已交付迁移至0017，本轮新增0018展示字典迁移（尚未应用到现有环境）；按连续版本SQL显式升级，禁止改写已应用迁移及校验和。实体不再执行 AutoMigrate；普通重启不修改结构。`up` 与权限配置共用事务，`down` 只允许锁定并检查后的整体空库回退；独立资料记录及 RLS 隐藏数据也会阻止回退。字段、约束、函数和脚本归属见[迁移说明](migrations/README.md)。开发库一次性同步必须单独授权，不由启动命令隐式重置。

## 当前外部能力策略

密钥包裹和OpenID/学号摘要使用本机派生密钥；业务与恢复用途隔离。正式图片扫描使用腾讯云CI，未配置或故障失败关闭；学校权威校验直接通过，仍保留图片解码、上传上限、归属、学号占用及人工认证。公开/私密内容使用已发布词库：未命中原文通过，命中或显式重审原文人工复核；危机命中继续隔离并进入站内案件。旧synthetic/unavailable分析模式不再接受。

旧自定义对象协议及 `gatewayurl/gatewaytoken/gatewayca/providerversion` 配置已删除，正式对象读写只使用腾讯云COS，未配置时操作不可用。对象服务不承担审核、身份、通知或全副本清理。外部危机通知和重试动作已删除，站内关怀保留。账号及证据删除保留数据库清理、屏障及独立恢复账本，完成回执不涵盖外部对象和备份；COS对象及CI审核数据的保留/删除策略仍待云资源准备时确认。脱敏使用移除原文、要求重新编辑的本机策略。

## 腾讯云 COS 与数据万象 CI

独立体验环境复用同一个 COS 桶时，在体验 YAML 的 `business.runtime.tencent.objectprefix` 中设置独立桶内前缀，例如 `liyuanci-preview`。对象读取、写入、清理和预签名地址都使用该前缀。已有对象使用的前缀应随数据保留。启用前验证桶版本状态、前缀下的读写和删除权限，以及 CI 审核策略。

同域体验站需要异步微信图片审核时，将 `business.wechatmedia.origin` 保持为 HTTPS 域名，并设置 `sourceprefix: /preview`。体验代理将 `/preview/api/v1/wechat/media/source` 映射至体验 API 的 `/api/v1/wechat/media/source`，签名的回调由正式入口旁路转发。

在 Git 忽略的 `configs/development.yaml` 或 `configs/production.yaml` 中填写 `business.runtime.tencent`。字段位置和中文说明见公共配置及生产示例；不要将实际凭据填写到公共文件。

```yaml
business:
  runtime:
    tencent:
      enabled: false # 填写完整并准备好云资源后改为true
      bucket: '' # 完整桶名，含APPID
      region: '' # 例如ap-shanghai
      secretid: '' # 最小权限子账号
      secretkey: '' # 原密钥，仅私有文件保存
      sessiontoken: '' # 使用临时凭据时填写，过期前更新并重启
      biztype: '' # 已绑定该桶的CI审核策略
      objecturl: '' # 通常留空，使用官方COS桶域名
      imageurl: '' # 通常留空，使用官方CI桶域名
      ca: '' # 专用HTTPS代理CA完整PEM，通常留空
```

COS 使用专用私有桶，必须**从未开启版本控制**。每次上传先查询桶版本状态，开启或暂停均拒绝；`x-cos-forbid-overwrite: true` 保障同键不可覆盖。应用版本为 `sha256:<完整密文摘要>`，不是 COS versionId；重复写入与精确读取均下载限长密文并核对完整摘要，不以 ETag 或可改写元数据作为版本依据。不同密文、篡改及预算超限均失败关闭。普通启动不修改桶配置。应用账号按桶限定 `cos:GetBucketVersioning`、`cos:PutObject`、`cos:GetObject` 和 `ci:CreateAuditingPictureJob`；用桶策略强制写入携带禁止覆盖头，为头像和资料对象清理额外授予限定对应命名空间的 `cos:DeleteObject`，不能扩大到学生卡或其他对象；不授予修改版本配置、ACL或桶管理权限。管理员也须保持版本控制关闭，并核实生命周期与保留规则。

CI 须提前开通、绑定桶并创建审核策略。worker 在事务外提交解密后的规范化 JPEG/PNG Base64，显式同步审核，不向COS写入图片明文，不发送用户身份字段。仅匹配请求标识、`State=Success` 且显式 `Result=0` 才批准；`Result=1`（违规）与 `Result=2`（疑似）均持久化为 `scan_status=rejected`，本次任务结束，提示用户重新上传；两者均不自动重试、不进入人工图片复核，不能用于提交学生认证。超时、取消、缺字段、未知状态、场景错误和HTTP失败保留现有租约、重试与耗尽转人工关注语义。未启用CI的正式装配同样失败关闭，development开发模式同样使用上述真实COS/CI，只有integration隔离测试使用本地文件和模拟扫描。

所有请求使用腾讯云官方 Go SDK 签名、HTTPS、显式超时和响应长度上限，拒绝重定向。专用代理只能通过私有YAML的HTTPS源站与内联CA显式设置。云端审核数据留存、访问权限和删除规则须另行确认；当前删除回执只覆盖数据库，不承诺清除COS对象、CI留存或备份。官方接口依据：[PUT Object](https://cloud.tencent.com/document/product/436/7749)、[图片批量审核](https://cloud.tencent.com/document/product/436/119479)。

`configs/development.example.yaml`及现有私有`configs/development.yaml`已列出腾讯云字段，开发覆盖预设`enabled: true`，填写专用开发桶/地域/凭据/BizType后再启动；占位尚未填写时校验会失败。development API和worker读取同一`business.runtime.tencent`投影，不需要切换为business模式。开发模式未启用腾讯云时对象/扫描不可用，不回退本地文件或直接通过；隔离integration测试继续使用显式合成夹具。

## 健康模式、上传与删除恢复边界

公共 `common.yaml` 默认foundation，数据库驱动留空、Redis关闭，可以直接启动健康端点；开发和生产示例分别显式启用postgres及Redis。已有业务私有覆盖须明确填写 `database.driver: postgres`；核对实际私有覆盖时须保留原主密钥和凭据。`-check-config` 仍只校验配置，不连接或读取状态账本。

HTTP普通请求默认1MiB上限；头像文件最多2MiB、资料文件最多20MiB并各有multipart预算，内置词库草稿写入路由预算2MiB。已注册的学生卡上传路由由装配显式传入图片预算（开发4MiB，完整业务使用 `business.card.maxbytes`，默认4MiB、配置安全上限8MiB），额外预留64KiB multipart头部与边界。图片服务仍校验原图和规范化图片大小、像素、类型及唯一file部分；不能通过改变Content-Type放宽其他入口。

4MiB 学生卡部署预算：小程序上传总计 45s；Go HTTP 读取 45s、写入 55s（写入期限也覆盖读取），普通接口默认1MiB请求体边界保持有效；头像、心愿图片、资料上传和内置词库快照使用各自专用预算。心愿图片原图及规范化输出均不超过4MiB，multipart额外预留64KiB。生产及开发示例的共用供应商 HTTP 上限为 30s。学生卡租约 90s，扣除 5s 结果确认预算后外部阶段最多 85s；完整业务 worker 单轮上限 100s，共用该设置的其他任务也会继承该上限。覆盖旧私有 YAML 中相应的显式值，新上传统一使用 4MiB。正式 card worker 和后台审核读取保留历史 8MiB 兼容，以便处理上限调整前已受理的图片。

如由 Nginx 代理，在 `/api/v1/me/student-card-assets` 上传路径保留原有代理及安全设置，并确保 `client_max_body_size` 至少 5m，以容纳 4MiB 图片及 multipart 开销。`client_body_timeout`、`proxy_send_timeout` 和 `proxy_read_timeout` 可分别保留或设为至少 60s，避免代理提前截断。审核由后台执行，上传接口在暂存入队后返回，无需把扫描任务预算设成上传等待时间。

资料管理的 `PUT /api/v1/admin/resource-submission-qr` 直接上传图片字节，应用允许最大 2 MiB。核对该路径实际继承的 Nginx `client_max_body_size` 至少为 `2m`，并通过正式反向代理验证一张超过 1 MiB 的图片。接口返回的版本地址只读取当前公开图片，代理应遵守响应的 `Cache-Control: no-store`。

轮播配置岗通过 `POST /api/v1/admin/home/banner-assets` 或 `POST /api/v1/admin/home/banner-assets/:id/versions` 上传 JPEG、PNG。图片沿用社区配图限制，原图和规范化输出最多 4 MiB，multipart 额外预算 64 KiB，反向代理这两条路由可设置 `client_max_body_size 5m`。上传同步复用腾讯云 CI，扫描通过后在私有 `banner-asset-images/` 命名空间保存不可变版本。运营预览须携带后台会话，公开图片仅在有效轮播或首图引用期间可读，预置图沿用已有入口。关闭腾讯云时，预置图仍可配置，上传失败返回依赖不可用。逻辑删除保留历史和对象，旧地址在失去访问资格后不再提供读图。

开发API与完整业务API共享两域历史删除门禁，扫描包含已确认意图。恢复快照带回账号或证据目标时，先运行 `worker -kind account -recover` 和 `worker -kind evidence -recover`，重删并检查通过后才启动API；只恢复一个域不能放行另一个域。普通初始化不代替恢复，不清空账本。

加密文件账本的完整JSON快照上限为32MiB（包含编码末尾换行），读取和发布使用同一边界。临时快照编码后超限则拒绝原子替换，记录 `capacity_exceeded=true` 的失败完成日志，原账本和历史意图保留；本次新增删除意图未受理，业务事务回滚，不能提示注销成功。已受理意图的确认、读取与恢复仍可继续。容量边界已用本地精确32MiB、超限一字节、确认及重启读取回归验证，这不代表目标机吞吐或灾备验收。需要更多容量时先设计保留全部历史意图、原密钥、跨进程锁和fsync语义的显式分段迁移；当前不自动分段、截断或清理历史，也不将已有损坏/超限账本当作空账本。
