# 单仓库检查与发布

Go 服务保留在仓库根目录，[Web 和 Worker](../web/README.md) 位于 `web/`，[iOS](../ios/README.md) 位于 `ios/`。同一项功能的接口、客户端和测试可以放在同一个 PR 中。统一入口为 [oracle.yml](../.github/workflows/oracle.yml)。

## 事件与结果

| 事件 | 行为 |
| --- | --- |
| 向 main 提交 PR | 运行隐私与发布脚本测试、Go 静态分析、竞态测试和构建、PostgreSQL 隔离、Web 浏览器测试和 Worker 离线打包。生成 PR 审查报告。没有生产发布步骤。 |
| 合并到 main | GitHub 收到 push 后重新检查合并提交。通过 `Monorepo checks` 后检查 Cloudflare 配置，依次验证 Oracle 两个接收目标、更新 Webchat、更新 Agent、发布 Worker 和静态资源、校验线上页面与匿名访问。 |
| 手动 verify | 在 main 选择 agent 或 webchat 只验证上传，不替换二进制、不重启。选择 edge 只执行 Wrangler 离线验证。 |
| 手动 deploy | 在 main 单独选择 agent、webchat 或 edge，检查通过后只发布所选目标。 |

iOS 测试和构建仅在本地按需运行。在 Mac 上进入 `ios/`，执行 `bash ../.github/ci/ios.sh` 即可运行 Swift 和模拟器测试并构建未签名应用。GitHub Actions 不依赖 macOS 运行器，也不签名或上传 TestFlight。

自动发布覆盖每次正常的 main 更新，包括仅修改文档或 iOS 的合并。GitHub 跳过指令（例如 `[skip actions]`）会阻止触发，合并时应检查最终提交消息。要保留 CI 并暂停自动和手动生产更新，在仓库级 Actions Variables 设置 `PAUSE_DEPLOY=true`。恢复后需重新运行对应工作流或触发新的 main 更新。

## 首次切换

1. 在主仓库 Settings → Environments 中使用 `oracle-cloud`，只允许 main 分支。GitHub 不会把另一个仓库的环境密钥随代码转移。以下变量全部使用 Environment secrets，禁止写入源码、日志和应用包。

   | 目标 | 名称 |
   | --- | --- |
   | Oracle Cloud | `OCI_SSH_HOST`、`OCI_DEPLOY_KEY`、`OCI_HOST_KEY` |
   | Cloudflare | `CLOUDFLARE_ACCOUNT_ID`、`CLOUDFLARE_API_TOKEN`、`WORKER_NAME`、`WEBCHAT_HOST`、`WEBCHAT_ZONE` |

2. 从受信任的原配置重新录入 Worker 名称、账号、主机名和区域。若原令牌不可用，请为目标账号和区域签发专用令牌，权限限 Workers Scripts 编辑、Workers Routes 编辑和 Zone 读取。密钥名称可通过 `gh secret list --env oracle-cloud` 核对。预检会检查五项 Cloudflare 配置是否存在，不能验证其值或线上权限。
3. 确认 Oracle 已安装经审阅的当前 [受限接收器](../deploy/pa-release)，并完成服务端的 [Google 和 GitHub 登录](ios-login.md)及 [Google 连接器](ios-connectors.md) 配置。发布不会自动更新已安装的接收器：运维须分别计算审阅版文件与 `/usr/local/sbin/pa-release` 的 SHA-256 并核对一致，确认属主 root、模式 0755，以及数据库备份可恢复；不一致时先按受控变更流程更新接收器。服务端停止 Webchat 后以单事务执行内嵌迁移，发布不会同步本机配置或 OAuth 密钥。
4. 切换发布来源前，在旧 Web 仓库设置仓库变量 `PAUSE_DEPLOY=true`，避免两个工作流覆盖同一 Worker。等待旧发布结束。确认新流程成功后再决定旧仓库的保留方式。
5. 首次 PR 出现 `Monorepo checks` 后，可在 main 的 Ruleset 中将它设为必要状态检查。工作流本身会阻止未通过检查的部署，合并按钮能否使用由分支规则控制。

切换前，运维可在审阅过的源码副本运行 `sha256sum deploy/pa-release`，在目标机运行 `sha256sum /usr/local/sbin/pa-release` 与 `stat -c '%U:%a' /usr/local/sbin/pa-release`，核对摘要相同且结果为 `root:755`。在目标机运行 `sudo -u pa_webchat /usr/local/bin/webchat release-compatibility`：只有输出 `webchat-atomic-interest-v1` 且退出码为 0 的旧程序才可自动恢复，首次从更早版本切换时该检查预期失败，须事先准备兼容程序和已演练的数据库备份恢复方案。

维护窗口须停止其他使用 Webchat 数据库角色的客户端，并阻止它们在迁移期间重新连接；停止服务后可由管理员查询 `SELECT count(*) FROM pg_stat_activity WHERE datname=current_database() AND usename='pa_webchat';`，确认结果为 0。迁移程序也会在执行前检查现存运行角色连接并拒绝非零结果，但该瞬时检查本身不阻止之后的新连接，维护窗口的访问控制仍是运维前提。

恢复或重新启用服务前，由数据库管理员在 Webchat 库检查 `webchat.claim_scheduled(integer)` 和 `webchat.claim_interest_scheduled(integer)` 的定义及运行角色执行权限，确认前者排除、后者只领取 `interest_brief`，再检查任务状态和待发队列；不要对生产库使用本地隔离测试脚本。这些步骤是运维前置条件，仓库变更不会自动操作远端。

`webchat-atomic-interest-v1` 是发布恢复兼容契约：同一标识的程序须能安全使用彼此完成迁移后的数据库，并保留历史隔离和分队列；未来出现不兼容的表或行为时必须更换标识，不能仅沿用字符串。该标识不是签名，不能替代受信任上传及构建流程。

## 验收与恢复

每次上传前校验 main 当前 SHA，Oracle 只接收带 SHA-256 校验的 Linux ARM64 程序。首次应用迁移 006 后，旧的内存会话需要重新登录一次。后续发布沿用原库、数据密钥和域名时，[未过期的会话](ios-login.md#会话恢复与发布验收)可跨重启使用。Agent 更新的是 `personal-agent.service`，不重启单独运行的 Telegram 服务。Cloudflare 使用已通过测试的 `web/dist` 和同一提交的 Worker，发布后比较页面、静态文件和受保护接口的匿名响应。

两个云服务无法进行跨平台事务回滚。任一步失败会停止后续步骤，已成功的目标可能保留新版本。Webchat 候选须返回兼容标识；迁移或健康检查失败后，仅当旧程序也返回标识且其完整迁移成功才重启旧程序，否则保持停止。首次从不支持标识的旧程序升级时，失败后须由运维核对数据库状态及兼容程序再恢复，不能直接启动旧版。连接意外中断时事务结果可能未知，必须复核数据库和队列；不要仅凭匿名 401 确认兼容。

首发失败的管理员兼容前滚（不降级、不扩大权限）：确认 `webchat.service` 已停止且 `pg_stat_activity` 中 `usename='pa_webchat'` 为 0 后，核对审阅版二进制 SHA-256 与属主/模式，将兼容程序安装到接收器使用的同一路径，例如 `install -o root -g root -m 0755 /path/to/reviewed-webchat /usr/local/bin/webchat`；以服务角色执行 `/usr/local/bin/webchat release-compatibility`，必须输出 `webchat-atomic-interest-v1` 且退出码为 0。随后由 postgres OS 用户执行 `/usr/local/bin/webchat migrate --db pa_webchat --port <已核对的本地端口>`（默认 5432），成功后 `systemctl start webchat.service`，再用 `curl -sS -o /dev/null -w '%{http_code}' http://127.0.0.1:8788/v1/session` 确认匿名响应为 401，并按上文复核两条 claim 函数、任务状态和待发队列。迁移再次失败时保持服务停止，继续用同一兼容程序向前修复；不要启动首发前旧程序或手工改库。`deploy/check-webchat-release.sh` 已在隔离 PostgreSQL 中演练该路径：首发候选迁移失败后接收器保持停止且不恢复不兼容备份，管理员前滚后见证任务与队列定义保持不变。
