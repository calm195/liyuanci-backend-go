# 同机体验服务配置

此目录提供待安装的独立体验服务模板。正式端继续使用其现有服务、库和微信推送地址。拓扑、容量预算与验收条件见[同机双服务体验方案](../../../docs/reviews/same-host-preview-services-2026-12-07.md)。

- 将本版本 Linux 二进制放入 `/opt/liyuanci-preview/bin`，体验管理端静态文件放入 `/opt/liyuanci-preview/admin`。准备同名的受限系统用户及其独立状态目录，权限设为 `0700`。在 `/etc/liyuanci-preview` 使用对应制品的 `common.yaml`、资源及词库文件，以生产示例准备私有 `production.yaml`，合入本目录的体验覆盖值。填写独立主密钥、数据库、Redis、后台账号及 COS 凭据。微信使用同 AppID 的安全模式凭据。
- 按 `postgres.sql.example` 和 `pg_hba.conf.example` 创建并限制体验库及角色，核对普通业务角色访问边界后加载数据库连接规则。确认实际库名后再单独迁移和初始化。Redis 将示例放到私有路径 `/etc/liyuanci-preview/redis.conf`，填写同一体验口令并创建专属数据目录。
- 按示例建立体验 HTTPS 站点以及独立 systemd 单元。确认 `systemctl show liyuanci-preview.slice` 中限额有效。所有体验进程由 `liyuanci-preview.target` 管理，停机验收时用 `systemctl stop liyuanci-preview.target`，同时保持镜像开启。
- 同域体验模式的后台使用 `nginx-local-admin.conf.example`。Termius 在本机回环端口 `18083` 转发到服务器回环端口 `18083`，通过原始 Host 保留端口，供浏览器同源登录验证。
- `nginx-relay.inc` 放在正式虚拟主机的 server 级。仅在正式站点原回调的精确 location 插入 `nginx-mirror.inc`，主 upstream 和原代理设置照旧。建议只为该路径使用不含签名查询串的访问日志格式。关闭镜像时移除此 include，经配置检查后平滑加载。
- 回调进程只接受回环连接，使用转发目录锁和有界持久文件队列。队列出错时记录失败，不能阻止正式回调。完全停机期间未入队的体验回调需要重新送审。

隔离演练复跑前先用 `make build` 构建本机 Go 制品。以本机支持 mirror 模块的 Nginx 二进制运行：

```sh
python3 -B scripts/integration.py --suite preview_shutdown --preview-nginx /absolute/path/to/nginx
```

演练使用临时数据库与 Redis，通过真实 Nginx 镜像转发，微信和 COS 使用本地协议夹具。macOS 上逐个停止体验 target 对应的进程。systemd 的目标机停机传播和 cgroup 限额仍需在目标 Linux 另验。
