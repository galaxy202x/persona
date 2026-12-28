# 豆包语音转写（`doubao-asr`）

[English](README.md) · [扩展开发](../../docs/development.md) · [安装](../../docs/installation.md)

基于**豆包输入法安卓客户端使用的非官方私有语音接口**实现的 Persona `transcription` Provider，为对话听写、会议与录音文件转写提供标准 Persona Transcription Protocol，并附带文件转写与本地术语纠错助手工具。

> [!WARNING]
> **合规与稳定性声明**
> - 本扩展是非官方、逆向对接豆包输入法安卓客户端私有语音接口的集成，**并非豆包/字节跳动官方合作**；对方不提供任何稳定性承诺，接口可能随时变更、限流或失效。
> - 本扩展仅供**个人学习与本机自用**，使用者需自行遵守所在司法辖区适用的服务条款与法律法规。
> - 音频会发送至豆包服务主机（`frontier-audio-ime-ws.doubao.com`），设备注册请求发送至 `log-klink.zijieapi.com`。
> - 扩展内置一个固定的**客户端标识**（`app_key`），所有同版本安卓客户端发送的都是同一个值。它是公开的客户端常量，**不是账号、设备或个人密钥**；每台设备的 device ID 在首次运行时由服务端注册下发。若上游客户端更换该固定值，可用可选的 `app_key` 密钥覆盖。

## 扩展点

| 扩展点 | 贡献 | 行为 |
| --- | --- | --- |
| `transcription` | `doubaoasr` | 通过 Hub 转写 WebSocket（`GET /transcription/doubaoasr/ws`）支持实时与回放任务，带中间文本；`GET /transcription/doubaoasr/info` 报告是否就绪。最多 2 个并发任务。 |
| `mcp_tools` | `doubaoasr_transcribe` | 转写本机音频文件路径或 Base64 音频（16 kHz 单声道 PCM/WAV；环境中有 `ffmpeg` 时支持 m4a/mp3/ogg 等容器）。 |
| `mcp_tools` | `doubaoasr_learn` | 把本地确定性纠错规则写入扩展数据目录；规则只影响之后的转写文本，不会发送给豆包。 |
| `assistant` | `doubao-asr` | 何时以及如何调用转写与学习工具的指令。 |

## 安装与启用

1. 从公开市场或本地包安装扩展（见[安装指南](../../docs/installation.md)）。
2. **App Key** 密钥通常留空即可：内置固定客户端标识让全新安装无需配置。只有当上游客户端更换该值、且你拿到新值时才需要填写。
3. 在 Persona App 的录音/听写设置中选择 **豆包语音识别（Doubao ASR）** 作为转写 Provider，或在 Hub 命令行中设置：

   ```sh
   personad settings set assistant.meeting_transcription_extension 'doubao-asr/doubaoasr' --apply
   personad settings set assistant.dictation_transcription_extension 'doubao-asr/doubaoasr' --apply
   ```

本扩展只贡献标准 `transcription` Provider，不申请 `speech.provide` hub 权限，仅访问声明的两个网络主机。需要 Extension Protocol 1；manifest 声明的 Hub 构建号下限为 `>=202612141557`。

## 本地词表与纠错

豆包服务端不支持热词，扩展在本机对识别文本做后处理，优先级如下：

1. 通过 `doubaoasr_learn` 学习的规则（`<DataDir>/vocabulary.json`，原子写入，权限 `0600`）；
2. Hub 在单次任务 `start.glossary` 中下发的词表（不落盘，并发任务间隔离）；
3. 扩展配置中的静态 `vocabulary` 设置。

每行可以是一个标准词（整词归一，如 `acme.billing_api`），或一条精确映射（`识别形式=>正确形式`，也支持单个 `=`）；`#` 开头为注释。英文按整词边界匹配，中文按子串匹配。

## 音频支持

- WAV（16-bit PCM 或 32-bit float，自动混音并重采样到 16 kHz 单声道）、原始 16 kHz 单声道 PCM16、Base64 音频。
- Hub 机器上有 `ffmpeg` 时，可先转换 m4a、mp3、ogg 等常见压缩格式。
- 启用 Hub 沙箱时，文件工具只能读取沙箱可见路径；如需转写其他位置的文件，请传 `audio_base64`。

## 已知限制

- 不提供逐字时间戳与说话人分离；句子时间按 PCM 窗口位置估算。
- 首次设备注册结果缓存在 `<DataDir>/doubao-device.json`（`0600`）。新设备 ID 可能需要数秒生效；扩展会用退避策略重试同一 ID，并在失败后重新注册一次。
- 私有协议没有公开文档，可能无预警失效；出错时直接报错，不会自动回退到其他 Provider。

## 开发与测试

```sh
go -C extensions/doubao-asr test .
gofmt -l extensions/doubao-asr
```

测试使用假的 HTTP/WebSocket 端点，不会联系豆包服务。用仓库脚本打包：

```sh
scripts/package.sh doubao-asr
```

## 许可证

扩展代码采用 [MIT License](assets/LICENSE)。图标为本扩展贡献者绘制的原创作品，完整归属说明见同一文件。
