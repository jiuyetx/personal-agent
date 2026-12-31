# 兴趣简报预览开发说明

预览默认不创建定时任务。它默认没有任何读取权限。服务端配置 `WEBCHAT_INTEREST_GRANTS` 是 JSON 数组，每一项需要明确指定用户 ID、授权的分类及来源名与允许链接域名。招聘快照的 `jobs` 和将资料发送给模型的 `model` 各自独立，缺省均为 false。以下名称是合成示例，不会匹配真实源。

```json
[{"owner":123,"sources":[{"category":"示例分类","feed":"示例来源","hosts":["example.com"]}],"jobs":false,"model":false}]
```

预览接口仅接受已登录且已授权用户，`POST /v1/interest-preview` 请求体 `{"days":0,"jobs":false}` 对应最近 24 小时，`days` 为 1 至 7 对应前一天到前七天各自的北京时间自然日。`{"days":0,"jobs":true}` 单独预览当前招聘快照，需要独立招聘授权。`{"days":0,"include_jobs":true}` 把最近 24 小时文章与最多两条当前岗位放在一起。预览不修改调度进度。来源输出仅包含来源指纹，错误不包含本机路径。

`TestInterestReplay` 是离线开发回放工具，默认跳过。把获授权的快照放在权限受限的临时目录，目录包括 `list.json`、对应数字命名的文章文件、`jobs.json` 和 `grant.json`，后者格式是上方数组中的一个对象。然后使用 `INTEREST_REPLAY_DIR=/该临时目录 go test ./internal/webchat -run '^TestInterestReplay$' -v -count=1`。加 `INTEREST_REPLAY_AT=2026-12-30T23:59:55+08:00` 可固定回放截止时间。该测试以回放时间模拟导出检查时间，因此输出不能证明采集系统健康。只有 `grant.json` 显式设置 `"model":true` 且加 `INTEREST_REPLAY_MODEL=qwen3.5:4b` 时，才会把候选资料发给本机 127.0.0.1 的 Ollama，不带工具，必须在资料用途获授权的环境使用。输出包含资料及链接，应保存在受限位置。

英文内容采用固定的少量受支持事实类别，每条中文表述须有完整原句和对应规则作证。模型只能提议类别与原文证据，不能直接写事实或链接，模型失败时只保留规则已核实的条目。规则刻意保守，未覆盖的英文内容会跳过。链接检查仅证明 HTTP 端点可达，岗位是否仍开放应在官方页面核对。定时任务与进度规则见 [定时任务说明](scheduled-tasks.md)。
