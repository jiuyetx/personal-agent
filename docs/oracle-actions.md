# Oracle Cloud 发布

现有 Linux ARM64 实例运行 [systemd 服务](../deploy/personal-agent.service)。工作流只更新 /opt/personal-agent/agent。数据库迁移、初始配置、Mac 网关和知识库同步独立维护。涉及新表时，先核对并执行兼容上一版的迁移。

## 日常发布

推送 main 或打开拉取请求会运行 Go 检查、竞态测试、交叉编译和发布程序测试。只有手动选择 main 才会进入受保护的 oracle-cloud 环境。在 GitHub 的 Actions → Oracle Cloud → Run workflow 操作，或在项目目录执行下列命令之一。

~~~sh
# 默认只验证 SSH、传输、校验和、架构和现有服务状态，随后删除临时文件。
gh workflow run oracle.yml --ref main -f mode=verify

# 正式替换并重启，微信接收会短暂中断。
gh workflow run oracle.yml --ref main -f mode=deploy
~~~

发布前核对 main 的提交。早期运行的 Re-run 会使用当时的提交。发布任务串行执行，服务器也使用文件锁。正式发布保留 agent.previous，等待 systemd 就绪并检查同一进程的看门狗心跳。检查失败时尝试恢复旧程序并重启，任务仍标记为失败。请在实例上检查 systemctl status personal-agent 和 journalctl -u personal-agent，避免将日志复制到 Actions。回滚不撤销数据库变更。验证模式不会测试新程序的线上业务行为。

## 运行配置

- 应用默认读 ~/.config/personal-agent。Go 主程序可通过 PA_CONFIG_DIR 指向绝对目录。PERSONAL_AGENT_INDEX 指定索引文件，命令行 -index 优先。Mac 辅助脚本沿用默认目录。
- PA_CLOUD 在本机留空。云端服务使用 serve。check 供停服维护期间检查依赖，会争用租约，不在发布流程运行。
- 将 postgres.json、cloud.json、wechat.json、bridge.key 留在对应主机的私有目录，目录权限 700，文件权限 600。网关的 bridge.json 由 Mac 单独管理。不要上传聊天记录、登录二维码、知识库、配置备份或管理员 SSH 身份。
- [.env.example](../.env.example) 只展示变量名和示例。程序不自动加载 .env。首次配置中间件前，由管理员在 Mac 上手动加载仓库外的 provision.env，再执行 python3 deploy/provision.py。PA_MQ_SSH_HOST 必填，PA_MQ_HOST_KEY_ALIAS 用于匹配已验证的主机密钥。首次生成 cloud.json 还需 PA_BROKER 和 PA_BRIDGE_URL，已有文件优先。该脚本会修改中间件权限，日常发布无需执行。

## 安装或轮换发布密钥

1. 在管理员机器的临时私有目录生成独立的 Ed25519 密钥对。通过已有的可信管理连接只将公钥、deploy/pa-release 和 deploy/install-receiver.sh 放到实例的同一目录，核对脚本后在该目录执行 `sudo bash install-receiver.sh deploy.pub`。公钥文件名按实际情况调整。此操作替换 pa-deploy 的发布公钥。
2. 在仓库 Settings → Environments 创建 oracle-cloud，只允许 main 分支，禁止同名标签。配置以下三个环境 Secrets。用可信管理通道核对服务器公钥，禁止使用未经校验的网络扫描结果。

| Secret | 内容 |
| --- | --- |
| OCI_SSH_HOST | 实例可达的 IPv4 地址，SSH 使用现有 22 端口 |
| OCI_HOST_KEY | 服务器 /etc/ssh/ssh_host_ed25519_key.pub 的前两列 |
| OCI_DEPLOY_KEY | 仅供发布使用的 OpenSSH 私钥全文 |

3. 完成 verify 后删除临时私钥。撤销时删除环境 Secrets 和服务器 /var/lib/pa-deploy/.ssh/authorized_keys 里的对应公钥。
4. 部署账号只允许通过固定命令传入发布模式、摘要和二进制流，禁止交互式 Shell 和转发。发布者仍可让新程序以 personal-agent 身份访问业务数据。应严格限制 main 写入权、工作流修改权和环境管理权。不要给普通测试任务注入部署凭据。
