# Bark 主动推送

单用户部署可使用 Bark 接收工作完成提醒。Webchat 只为明确绑定的账号投递到指定设备。推送不含任务名、对话正文和报告内容。手机上的 Bark 是独立收件端，退出 Personal Agent 不会解除服务端绑定。更换设备或停用时应移除服务端配置。

## 投递方式

工作状态、消息和待发送标记在同一数据库事务中保存。未启用 APNs 且指定了设备密钥和收件账号时，Webchat 每 5 秒查找已到发送时间的工作事件，遵守该账号的免打扰时段。启用 APNs 后工作通知走 APNs。独立的待审批提醒继续沿用原来的 Bark 通道。

## 深链

通知打开 `personalagent://conversation/<事件 ID>` 定位到聊天里的工作消息。定时交付和日报使用 `personalagent://conversation/<会话 ID>?revision=<轮次>`。未登录时先登录，打开目标时服务端仍会校验账号权限。审批使用 `personalagent://action/<操作 ID>`。

## 配置

仅 webchat 服务需要环境变量（systemd unit 追加 `Environment=` 或 `EnvironmentFile=`）：

```sh
WEBCHAT_BARK_OWNER_ID=<numeric-owner-id>       # 需要接收通知的 Webchat 账号 ID
WEBCHAT_BARK_DEVICE_KEY=<your-bark-device-key>   # Bark App 设备密钥，等同投递凭证
WEBCHAT_BARK_SERVER=https://api.day.app          # 可选，默认公共服务；自建填自有地址
WEBCHAT_BARK_GROUP=personal-agent                # 可选，手机上的通知分组
WEBCHAT_BARK_URL=                                # 可选，兜底跳转 URL（Notice.URL 优先）
```

设备密钥只保存在服务端私有环境中，避免写入日志、代码库或通知正文。若未配置收件账号或设备密钥，Bark 不会发送工作通知。

## 可靠性

- 工作通知使用通用提示语及 `active` 级别。待发送记录最多保留 24 小时的发送资格，每次领取有两分钟租约，失败最多尝试 5 轮。进程重启后可以继续领取。
- Bark 客户端按事件 ID 做进程内去重。网络超时或发送成功后进程意外退出仍可能导致重复通知。聊天内同一交付只保存一条消息。
- 即使通知权限关闭或服务暂时不可用，重新打开聊天仍能读取已保存的消息。
