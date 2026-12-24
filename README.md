# 鲤源池 Go 后端

使用[管理端统计、故事与关怀配置](../docs/contracts/admin-optimization.v1.md)前，依次应用 0064、0065，按环境角色核对 `internal/testconfig/sql/restricted_roles.sql` 末尾两段增量授权。先升级 API 和全部投递进程，再开放管理端发布。0064 不推测历史首发时间。首次统一发布前保留原关怀配置，发布后不能退回只读取静态资料的进程。

面向校园用户的心愿互助、匿名交流与资料服务。API 与后台任务独立运行，PostgreSQL 保存业务权威数据及持久任务，Redis 提供共享限流和公开候选缓存。工程使用 Go 1.27.5+

开发入门与工程约定见 [开发者指南](DEVELOPER_GUIDE.md)，配置字段见 [配置说明](CONFIGURATION.md)，详细业务状态见 [功能链路](FUNCTIONALITY.md)，实际验证与交付边界见 [后端现状](../docs/development/backend/README.md)。

## 目录结构

```text
cmd/                          # 4个命令入口：参数、信号与退出状态
configs/                      # 公共YAML、环境覆盖模板、词库与公开资料
internal/
  app/                        # API/worker/初始化/迁移装配与资源生命周期
  config/                     # 严格配置校验与应用密钥派生
  contentquery/               # 公开内容候选、排序分页与缓存边界
  httpapi/                    # HTTP处理器、输入校验与响应映射
  modules/                    # 账号、心愿、聊天、树洞、审核、安全、隐私与资料
  execution/                  # 授权事务、锁、幂等、持久任务与调度
  platform/                   # 中间件客户端、日志、YAML与加密叶子能力
  adapters/                   # HTTPS供应商、本地运行与Redis业务适配
  entity/                     # 每表独立的ORM模型
  migration/                  # 显式迁移、模型清单及版本SQL
  testconfig/                 # 隔离集成测试配置与SQL夹具
migrations/                   # 专用SQL与迁移操作说明
scripts/                      # 统一管理入口、词库发布与原生集成
Makefile                      # 开发与检查命令
DEVELOPER_GUIDE.md             # 阅读路线、开发流程与详细运行说明
CONFIGURATION.md              # 配置字段、覆盖规则与供应商设置
FUNCTIONALITY.md              # 业务链路、状态与权限规则
```

请求沿 `httpapi → modules → execution/存储` 执行，由 `app` 注入依赖。业务模块不依赖装配或具体适配器；表结构由版本 SQL 管理，普通 API/worker 不执行 DDL。模块检索和依赖边界见 [代码组织](DEVELOPER_GUIDE.md#7-代码组织与重构边界)。

## 启动方式

### 本地业务环境

安装 Go 1.27.5+、Python 3，以及已启动的原生 PostgreSQL、Redis。数据库管理员须先创建专用业务库和拥有本库对象的普通应用账号，禁止超级用户、BYPASSRLS 或集群管理权限。

```sh
python3 -m pip install --target .local/tools/python -r scripts/requirements.txt
make build
make configure               # 首次生成私有开发配置，已有文件拒绝覆盖
# 编辑 configs/development.yaml：填写数据库、Redis及所需凭据
make check-config            # 离线校验
make migrate                 # 显式创建结构并配置应用账号权限
make init                    # 显式初始化首个后台账号、检索引用与 go-swd 内置词库
make doctor                  # 连接依赖诊断
make run                     # 前台API，默认127.0.0.1:8080
```

已有环境升级时先显式应用迁移 `0014_builtin_wordlist`，再使用新版本的 `make init` 初始化内置快照。初始化保留当前自定义词库和已发布的内置版本。后续从管理端查看上游差异并创建更新草稿。接口见[双词库审核增量](../docs/contracts/wordlist-dual.v0.2.1-r2.md)。

API 启动后，在另一个终端执行 `make wordlists`，通过后台鉴权接口发布开发词库。后台初始账号和口令从私有 YAML 读取。首次启用树洞还须填写 `whispers` 开发配置，并执行 `bin/migrate -config configs/development.yaml opaque-blocks`。

后台任务独立运行，按功能分别启动，每条命令占用一个终端或独立进程：

| 命令 | 职责 |
| --- | --- |
| `make worker KIND=card` | 学生卡扫描 |
| `make worker KIND=content` | 心愿、应愿、故事、聊天等普通内容审核 |
| `make worker KIND=whispers` | 树洞、昵称、暖评审核及胶囊任务 |
| `make worker KIND=account` | 账号注销清理 |
| `make worker KIND=evidence` | 独立证据清理 |

构建只生成 `server`、`worker`、`init`、`migrate` 四个命令。`worker -kind …` 与 `init` 在开发和生产共用入口，适配器由 YAML 模式决定；检查及恢复参数见 [进程与动作](CONFIGURATION.md#进程与动作)。

所有进程读取同一环境 YAML，使用同一组数据库分项字段及 `masterkey`。配置为 `configs/common.yaml` 合并私有环境覆盖，不读取环境变量或独立秘密文件；已有数据时不能直接更换主密钥或环境名。普通启动不迁移、不初始化、不重置数据，也不自动启停 PostgreSQL/Redis。

### 健康入口与生产运行

只检查程序启动时，构建后执行 `bin/server -config configs/common.yaml`。公共配置默认使用 `mode: foundation`、空 `database.driver` 和关闭的Redis，无需中间件或业务凭据；仅提供 `/healthz`、`/readyz`，没有业务路由。`/healthz` 返回存活状态，未装配业务依赖时 `/readyz` 返回503。开发与生产覆盖均须显式设置 `database.driver: postgres`、完整连接字段及 `redis.enabled: true`。

生产使用私有 `configs/production.yaml`，为上述 Make 命令指定 `CONFIG=configs/production.yaml`，并配置真实服务。当前只采用原生二进制，由宿主服务管理器管理 API 及五类 worker。首次装配、词库与屏蔽策略初始化、删除账本及恢复前两域重删步骤见 [生产流程](DEVELOPER_GUIDE.md#5-完整生产装配与上线流程)和[原生运行与恢复](DEVELOPER_GUIDE.md#6-无mq原生生产装配)。

包分配升级须显式应用至 `0023_account_mbti`（包含前序未应用迁移）。`0020` 增加账号报名资料，`0021` 增加每日任务库，`0022` 为已发布配对补建会话，`0023` 新增账号 MBTI。活动域持久化活动首次任务发布时间字段，发布结果后写入，关系清理后仍保持题库冻结。普通启动不变更表结构。学生入口 `/api/v1/matchmaking/activities`、运营入口 `/api/v1/admin/matchmaking/activities`；完整业务装配复用当前年级资源、词库及后台岗位会话。报名从账号资料生成加密快照并人工审核。包分配会话消息使用现有内容审核 worker。已结束活动按当前留存报名与已发布配对汇总。旧系统历史数据需另行迁移。

## 功能实现

| 模块 | 当前实现 | 关键规则 |
| --- | --- | --- |
| 认证与账号 | 微信登录、学生卡上传与扫描、人工认证、后台登录及岗位会话 | 学生与后台身份隔离；登录不等于认证通过；材料须属于本人 |
| 心愿与应愿 | 草稿、送审、上架、公开查询、应愿、唯一匹配、撤销、重招募与实现 | 明确发布意愿后审核通过自动上架；旧客户端保留ready手动上架，版本/资格/期限由服务端复核，无活跃条数限制 |
| 聊天与还愿 | 匹配会话、消息审核送达、通知、还愿故事与分享引用 | 会话结束后只读；未审消息不可送达；故事审核后才公开 |
| 悄悄鲤 | 文字树洞、三档身份、已审昵称、暖评、抱抱及本人时空胶囊 | 匿名标识不关联账号；胶囊须到期且审核通过才可读，列表仅提供合规解锁内容的短摘要 |
| 审核与治理 | 词库分流、人工复核、危机隔离、举报、处罚、申诉与屏蔽 | 岗位权限分开；解除处罚不恢复已隔离内容；晚到审核复核当前版本 |
| 平台用户 | 用户查询、详情与处罚历史，超管封禁/解封、禁言/取消禁言 | 必填理由，校验版本与幂等，保留加密审计 |
| 资料广场 | 认证用户查询、复制与四类反馈，后台分类及资料维护、COS文件上传/替换/签名下载 | 下线后才能编辑；链接和提取码加密；后端不访问外部网盘 |
| 包分配 | 活动发布、报名审核、人工配对、解释性评分、批量发布与每日任务 | 结果发布原子生成任务；未来正文不返回；退出、拉黑、资格失效和注销即时撤权 |
| 隐私与恢复 | 注销屏障、匿名回执、账号/证据异步清理与恢复前重删 | 受理不等于清理完成；独立加密账本保留删除意图；回执不涵盖外部对象或备份 |

学生卡图片扫描使用腾讯云数据万象 CI：通过才批准，疑似/违规拒绝并提示重新上传，故障重试；学校校验按当前规则直接通过。文字同时使用已发布的内置和自定义词库。内置高、中风险词默认进入人工复核，低风险词默认只记录提示。自定义词按现有分类和重审规则流转。腾讯云 COS 保存密文并按摘要精确读取；微信登录使用真实接口。

业务规则、状态及回退细节见 [FUNCTIONALITY.md](FUNCTIONALITY.md)。源码能力与正式验收分别记录，真实供应商、目标 Linux、真机、容量和独立灾备的剩余事项见 [缺陷与依赖](../docs/development/backend/defects.md)及[后续计划](../docs/development/backend/plan.md)。


## 本地质量检查

```sh
make fmt
make check
make lint       # 锁定版本的 Staticcheck
make vuln       # Go 官方可达漏洞检查
make build
python3 -m unittest discover -s scripts -p 'test_*.py'
make integration
# 只检查一个专项，例如：
make integration INTEGRATION_SUITE=whisper_text
```

`make check` 不注入数据库配置，会跳过需要外部依赖的用例。`make integration` 创建并清理本轮临时原生PostgreSQL/Redis，按 `scripts/integration.py` 的专项清单验证必需顶层用例，要求每个用例实际执行且通过；不使用现有开发库。完整清单覆盖账号、身份、命令锁、持久任务、心愿/匹配/聊天/故事、树洞/胶囊、治理、资料、包分配、迁移和运行入口。本轮全仓审核运行全部23组专项、48个必需顶层用例，详情见[审核记录](../docs/reviews/full-code-review-2026-11-13.md)。供应商与微信身份仍使用合成适配，不等同真实外部服务或真机验收。

## 展示字典与举报类型

`GET /api/v1/dictionaries` 返回数据库维护的全量展示字典与全局版本，不包含个人信息；历史标签即使停用仍返回。管理端通过 `/api/v1/admin/dictionaries` 读取、通过 `PUT /api/v1/admin/dictionaries/:type/:code` 修改名称与排序。仅超级管理员可写，必须提供当前 `expected_version` 和 `Idempotency-Key`；系统代码不能新增、删除或改名，只有资料反馈选项允许停用，状态和角色始终可见。展示修改不会改变权限、状态转换或固定反馈聚合字段。

举报类型通过独立的 `GET /api/v1/admin/report-types`、`PUT /api/v1/admin/report-types/:code` 管理，直接读写现有 `report_types` 表。运营可创建通用类型、改名、发布及停用，保留原稳定码、全局发布版本与事务审计。树洞和普通举报读取已发布的通用原因，课程评论另读专用原因。资源 YAML 的旧举报字段只保留解析兼容；年级仍使用现有 YAML 受控版本。

### 课程举报原因与跨广场标签

使用本次构建的迁移程序和对应环境的 YAML。先执行 `bin/migrate -config configs/development.yaml up`。该步骤连续升级到 0047，包含独立话题版本、故事话题继承、运营端公开预览和资料投稿二维码，在结构事务完成后分批回填现有公开内容。中断时可以重跑 `up`，或单独运行 `bin/migrate -config configs/development.yaml hashtags`。回填期间，新发布和撤回仍按当前公开版本维护关系。

将读取举报字典的 API 和 worker 更新到能识别场景的版本后，执行 `bin/migrate -config configs/development.yaml init-course-report-types`，四项初始原因会一次发布。重复执行保留人工改名和停用记录。同码异场景或同名异码会中止整批；按日志给出的保留码核对运营配置后重试。

新版小程序传入课程举报作用域即执行专用校验。确认旧包可升级后，可执行 `bin/migrate -config configs/development.yaml require-course-report-types` 结束兼容期；需要恢复旧包通用原因的提交时，执行 `bin/migrate -config configs/development.yaml allow-legacy-course-reports`。保留能识别场景的服务版本，避免向通用举报入口公布课程专用项。[接口契约](../docs/contracts/campus-improvements.v1.md)

从早于 `0018_display_dictionaries` 的版本升级时，同样先在目标库显式执行连续迁移，再发布依赖新字典结构的客户端。

### 资料投稿二维码

迁移完成后，首次上传前投稿入口返回版本 0 与空图片地址。运营审核员或超级管理员可在管理端的资料页面上传 PNG 或 JPEG。原图与规范化后的 PNG 均限 2 MiB，解码上限为 400 万像素。上传成功后，小程序重新读取 `GET /api/v1/resource-submission-qr` 即可获取当前版本的图片地址。替换后，旧地址返回 404。

发布包含用户头像和心愿配图的正式小程序时，在目标环境运行 `make check-config CONFIG=configs/production.yaml`，再核对私有配置中的 `business.wechatmedia.origin`、`token`、`encodingaeskey` 与微信公众平台安全模式推送设置。离线检查允许整体关闭图片检测；启用图片功能后，还需用正式 AppID 验收实际取图、审核回调及原请求键读取结果。


## 旧图只读盘点

构建后对指定环境 YAML 执行：

```sh
python3 scripts/manage.py inventory-images --config configs/development.yaml
```

命令将 JSON 输出到标准输出。报告包含心愿和悄悄话图片的安装、审核、回收及上传预约状态、正文版本引用数，以及当前仍保存在 PostgreSQL 的随机头像素材和投稿二维码数量。数据库查询使用只读事务，COS 只执行 GET 并核验已安装对象的存储 SHA-256 摘要。报告仅提供核对用的图片标识和技术状态。已安装对象存在缺失、摘要异常或无法验证时，先输出报告再返回非零退出码；在途或已进入回收的记录单独列出。盘点结果用于确定转换范围，转换所需的解密和明文字节校验在后续独立步骤执行。

## 业务图片存储切换

部署使用新图片格式的 API 和 worker 前，先对目标环境完成只读盘点，并在同一环境应用 `0051` 数据库迁移。该迁移只扩展表结构。随机头像的四张初始化素材也进入转换范围。学生卡继续使用原有加密对象和读取权限。

在维护窗口暂停相关上传、会改变图片归属或引用的操作及回收任务。确保在途上传完成或过期，审核回调已排空或可在切换后续办。旧版授权读图在准备阶段可以继续服务。为避免旧版回收任务遗漏新私有副本，停写从准备阶段持续到切换验证完成，实际窗口需要包含准备和二次回读时间。已失效的旧上传预约使用重新选图和新上传标识继续操作。

使用同一份目标 YAML 和同一个私有清单路径依次执行下列操作。`--quiesced` 表示操作者已完成停写和任务收口。清单目录需要预先存在，应由具备操作权限的人员保管。

```sh
python3 scripts/manage.py prepare-image-conversion --config "$media_target_config" --manifest "$media_manifest" --quiesced
python3 scripts/manage.py switch-image-conversion --config "$media_target_config" --manifest "$media_manifest" --quiesced
```

`prepare-image-conversion` 对源图片逐张核验，在私有 COS 写入新对象并回读校验。使用本机对象存储的开发或隔离环境可以用已配置的对象目录演练。准备步骤保留原引用，结果确定的同一清单可续跑。准备后，暂挂受影响的读图流量再执行 `switch-image-conversion`。切换用事务整体更新引用；对象核验失败、活跃任务或应迁集合变化时，整批中止。随后启动新版进程，验证公开图片、本人草稿、授权审核、旧地址撤权和学生卡，再恢复回调消费及图片写入。

开放写入前需要回退时，维持停写，先运行 `rollback-image-conversion` 恢复原引用，再恢复旧 API 和 worker，并验证读图及审核回调。取消本次转换或已完成回退后，可在停写期间以同样参数执行 `discard-image-conversion`，清理经核对无引用的新副本。回退前需保留旧 COS 对象及数据库历史 PNG。开启新格式写入后，若图片集合或现行引用变化，原清单回退会中止。需要降级时应先另行处理新增对象和删除、换图或撤权记录。

### 启用 COS 直传

完整业务模式启用 COS 后默认开放直传预约。核对目标私有桶从未开启版本控制，配置只覆盖 `media-staging/` 的启用规则，按最后修改时间满 1 天过期。使用环境对象前缀时，规则也包含该前缀，例如 `preview/media-staging/`。用于直传的子账号需能查询版本和生命周期配置，并能写入与读取该前缀。管理端源站需要 COS 跨域 POST 权限，小程序需要 COS 官方桶域名的 `uploadFile` 合法域名。 [COS 生命周期配置](https://cloud.tencent.com/document/product/436/17029) · [COS POST Object](https://cloud.tencent.com/document/product/436/14690)

心愿、悄悄话、个人头像、随机头像、投稿二维码、资料附件和首页素材先获取限时表单，将文件上传到私有临时对象，再用同一幂等键确认。表单限定对象键、精确字节数、私有 ACL 和禁止覆盖，5 分钟内可上传。确认票据有效期 30 分钟，绑定原会话、幂等键及请求。业务接口仍回读校验、审核并确认正式对象。学生卡沿用加密上传。

公开头像和授权资料附件沿用 5 分钟 COS 签名读地址。心愿、悄悄话、审核图片及投稿二维码继续通过业务接口鉴权和读取。心愿、悄悄话大图元数据只在当前访问权限有效时返回版本摘要。

将 `business.runtime.tencent.directuploads` 设为 `false` 可关闭新预约。预约接口返回 404 后客户端改用原上传入口，有效的已发票据可继续确认。签发或暂存对象回读不可用返回 `MEDIA_UPLOAD_DIRECT_UNAVAILABLE`，暂存对象缺失返回 `MEDIA_UPLOAD_STAGING_MISSING`。票据通过授权及签名校验后才可确认过期，返回 `MEDIA_UPLOAD_TICKET_EXPIRED`。这些确认错误发生在正式业务处理前。已发过确认且结果未知时，客户端使用原幂等键核实，保留同一个文件和业务字段。临时对象随生命周期回收。
