# 对话任务与主动跟进

iOS V4.3–V4.4 把个人任务、跟进和交付放进现有聊天时间线。日期使用北京时间。

## 在对话里使用

- 可以说「我下周五有个 Java 技术面试」或「帮我准备一份面试清单」。Agent 从当轮消息识别可以交付的工作，保存有来源的任务与步骤。在任务详情查看当前状态、结果和失败步骤。
- 可以说「看看我的任务」「暂停面试准备」「继续任务」「重新规划面试准备」。有同名任务时先查清具体任务再操作。重复委托会复用近期相同的任务。同一轮最多自动新建一项。
- 个人任务在服务端运行，交付阅读、分析、拟稿和练习材料。后台执行不携带外部写入工具。发邮件、改日历仍沿用预览及确认。持续读取连接账号需要在设置中明确启用，首次联接 OAuth 本身不会开启跟进。
- 可以说「22:00 到 08:00 免打扰」或「关闭免打扰」。免打扰期间继续生成对话消息，推送在时段结束后发送，过期后可在聊天内查看。

## 主动跟进

「设置 → 主动跟进与通知」可以单独选择 Gmail 和 Google 日历账号。后台约每 15 分钟检查已启用的账号。Gmail 只处理近期在收件箱中的未读重要邮件，排除推广。Google 日历检查未来 48 小时的冲突与面试，面试准备可直接交给后台任务。两项开关可独立关闭。Goal 到期和停滞建议按时间与来源去重，多项目合并，同类建议在近期多次跳过后降低频率。

任务失败、定时交付和报告完成继续留在同一条时间线。可以点开任务详情重试、暂停、恢复或取消。后台步骤沿用原有租约和重试机制。建议选项原子记录，重复选择或跳过后再提交会拒绝。旧客户端按原协议读取时间线，新版通过 `include=followups` 读取主动卡片。

## iOS 推送部署

生产 Webchat 需在服务的私有环境配置 `WEBCHAT_APNS_TEAM_ID`、`WEBCHAT_APNS_KEY_ID`、`WEBCHAT_APNS_TOPIC` 和 `WEBCHAT_APNS_KEY_FILE`。签名密钥文件应仅服务账户可读。未配置时，聊天时间线和后台任务仍运行，App 会显示推送未启用。

Apple 开发者账户需为 App ID 开启 Push Notifications，重新签发含该权限、App Group 和小组件配置的描述文件。开发签名用 `APNS_ENVIRONMENT=development`，发行签名用 `production`。App 取得系统许可后才注册设备。锁屏只显示通用提示，正文和建议通过已登录的时间线读取，点击通知定位到具体交付。退出登录会撤销当前会话的推送设备。APNs 队列按事件和设备去重，临时失败使用同一合并标识重试。

- [Apple 注册设备和签名说明](https://developer.apple.com/documentation/usernotifications/registering-your-app-with-apns)
- [Apple APNs 请求与去重字段](https://developer.apple.com/documentation/usernotifications/sending-notification-requests-to-apns)

## 验证

`deploy/check-webchat.sh` 在独立 PostgreSQL 验证任务识别、拒绝含糊请求、明确定时选项、任务恢复与交付、跨账号隔离、跟进去重、旧客户端兼容、推送重试和注销。可以设置 `WEBCHAT_TEST_AUTONOMY_RELAY` 指向本机模型中继，联测真实模型的任务识别与交付。APNs 协议自动化使用拦截传输，真机验证需要单独配置 Apple 签名及服务端凭据。
