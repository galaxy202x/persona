package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const toolName = "doubaoasr_transcribe"
const learnToolName = "doubaoasr_learn"
const maxAudioBytes = 100 << 20

type transcribeArgs struct {
	Path        string `json:"path"`
	AudioBase64 string `json:"audio_base64"`
	Format      string `json:"format"`
}

type learnArgs struct {
	Input  string `json:"input"`
	Output string `json:"output"`
}

// callMCP routes both declared tools. The manifest declares learn as a write
// tool, so the hub first calls describe and then do; call is reserved for the
// read-only transcribe tool. All three entry points share the same handler.
func (a *app) callMCP(ctx context.Context, raw json.RawMessage) (any, error) {
	var params wire.MCPToolCallParams
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, &ext.Error{Code: "invalid_params", Message: "请求格式不正确"}
	}
	switch params.Contribution {
	case toolName:
		return a.callTranscribe(ctx, params)
	case learnToolName:
		return a.learn(ctx, params.Args)
	default:
		return nil, &ext.Error{Code: wire.ErrorCodeNoContribution, Message: "unknown doubao ASR tool"}
	}
}

func (a *app) describeLearn(ctx context.Context, raw json.RawMessage) (any, error) {
	var params wire.MCPToolCallParams
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, &ext.Error{Code: "invalid_params", Message: "请求格式不正确"}
	}
	if params.Contribution != learnToolName {
		return nil, &ext.Error{Code: wire.ErrorCodeNoContribution, Message: "unknown doubao ASR tool"}
	}
	return wire.MCPToolDescribeResult{Summary: "将一条本地识别纠错规则写入本扩展的数据目录 vocabulary.json；只影响本机后续转写文本，不会改变豆包模型或发送词表。"}, nil
}

func (a *app) doLearn(ctx context.Context, raw json.RawMessage) (any, error) {
	var params wire.MCPToolDoParams
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, &ext.Error{Code: "invalid_params", Message: "请求格式不正确"}
	}
	if params.Contribution != learnToolName {
		return nil, &ext.Error{Code: wire.ErrorCodeNoContribution, Message: "unknown doubao ASR tool"}
	}
	return a.learn(ctx, params.Args)
}

func (a *app) learn(ctx context.Context, argsRaw wire.MCPToolArguments) (any, error) {
	var args learnArgs
	if len(argsRaw) > 0 {
		if err := json.Unmarshal(argsRaw, &args); err != nil {
			return nil, &ext.Error{Code: "invalid_params", Message: "学习参数格式不正确"}
		}
	}
	input := strings.TrimSpace(args.Input)
	output := strings.TrimSpace(args.Output)
	if input == "" || output == "" {
		return nil, &ext.Error{Code: "invalid_params", Message: "需要提供 input（原识别文本）和 output（正确写法）"}
	}
	_, dataDir, _ := a.configSnapshot()
	total, updated, err := LearnVocabulary(dataDir, input, output)
	if err != nil {
		return nil, &ext.Error{Code: "vocab_save_failed", Message: err.Error()}
	}
	// Every session reloads vocabulary.json, so the next transcribe job and
	// the next provider window already see the new rule; no restart needed.
	result := map[string]any{
		"saved":       true,
		"updated":     updated,
		"input":       input,
		"output":      output,
		"entry_count": total,
		"note":        "已保存到本机扩展词表，下一次转写即生效；这是本地文本纠错，不会改变豆包识别模型。",
	}
	encoded, _ := json.Marshal(result)
	return wire.MCPToolCallResult{Text: string(encoded)}, nil
}

func (a *app) callTranscribe(ctx context.Context, params wire.MCPToolCallParams) (any, error) {
	var args transcribeArgs
	if len(params.Args) == 0 {
		return nil, &ext.Error{Code: "invalid_params", Message: "需要提供 path 或 audio_base64"}
	}
	if err := json.Unmarshal(params.Args, &args); err != nil {
		return nil, &ext.Error{Code: "invalid_params", Message: "音频参数格式不正确"}
	}
	if args.Format == "" {
		args.Format = "auto"
	}
	if args.Format != "auto" && args.Format != "wav" && args.Format != "pcm" {
		return nil, &ext.Error{Code: "invalid_params", Message: "format 只能是 auto、wav 或 pcm"}
	}
	if args.Path == "" && args.AudioBase64 == "" {
		return nil, &ext.Error{Code: "invalid_params", Message: "需要提供 path 或 audio_base64"}
	}
	if args.Path != "" && args.AudioBase64 != "" {
		return nil, &ext.Error{Code: "invalid_params", Message: "path 和 audio_base64 只能二选一"}
	}

	payload, tempFile, err := loadAudio(args)
	if err != nil {
		return nil, &ext.Error{Code: "invalid_params", Message: err.Error()}
	}
	defer cleanupTemp(tempFile)

	pcm, err := decodeAudio(payload, args.Format)
	if err != nil {
		// Try ffmpeg for containers such as m4a/mp3/ogg. The extension grants
		// file access, but the host sandbox may still hide system binaries;
		// this error then tells the user to pre-convert to WAV/PCM.
		converted, convErr := convertWithFFmpeg(ctx, payload)
		if convErr != nil {
			return nil, &ext.Error{Code: "invalid_audio", Message: err.Error() + "；ffmpeg 转换也失败：" + convErr.Error()}
		}
		pcm, err = decodeAudio(converted, "wav")
		if err != nil {
			return nil, &ext.Error{Code: "invalid_audio", Message: err.Error()}
		}
	}
	if len(pcm) == 0 {
		return nil, &ext.Error{Code: "invalid_audio", Message: "音频为空"}
	}
	if len(pcm) > maxAudioBytes {
		return nil, &ext.Error{Code: "invalid_audio", Message: "音频过大，请控制在约 100 MB PCM 以内"}
	}

	client := a.client()
	recognizeCtx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	text, err := client.transcribePCM(recognizeCtx, pcm)
	if err != nil {
		code := "asr_failed"
		if strings.Contains(err.Error(), "未配置") {
			code = "missing_app_key"
		}
		return nil, &ext.Error{Code: code, Message: err.Error()}
	}
	result := map[string]any{
		"text":       text,
		"duration_s": roundDuration(durationSeconds(pcm)),
		"language":   "auto",
	}
	encoded, _ := json.Marshal(result)
	return wire.MCPToolCallResult{Text: string(encoded)}, nil
}

func loadAudio(args transcribeArgs) ([]byte, string, error) {
	if args.Path != "" {
		path := args.Path
		if !filepath.IsAbs(path) {
			return nil, "", fmt.Errorf("path 必须是绝对路径")
		}
		info, err := os.Stat(path)
		if err != nil {
			return nil, "", fmt.Errorf("读取音频文件失败: %w", err)
		}
		if info.IsDir() {
			return nil, "", fmt.Errorf("path 是目录而不是音频文件")
		}
		if info.Size() > maxAudioBytes {
			return nil, "", fmt.Errorf("音频文件过大，请控制在 100 MB 以内")
		}
		data, err := readFileBounded(path, maxAudioBytes)
		if err != nil {
			return nil, "", fmt.Errorf("读取音频文件失败: %w", err)
		}
		return data, "", nil
	}

	raw := strings.TrimSpace(args.AudioBase64)
	if comma := strings.Index(raw, ","); strings.HasPrefix(raw, "data:") && comma >= 0 {
		raw = raw[comma+1:]
	}
	data, err := base64.StdEncoding.DecodeString(raw)
	if err != nil {
		if data, err = base64.RawStdEncoding.DecodeString(raw); err != nil {
			return nil, "", fmt.Errorf("audio_base64 不是合法 Base64")
		}
	}
	if len(data) == 0 {
		return nil, "", fmt.Errorf("audio_base64 解码后为空")
	}
	if len(data) > maxAudioBytes {
		return nil, "", fmt.Errorf("音频过大，请控制在 100 MB 以内")
	}
	return data, "", nil
}

func readFileBounded(path string, maxBytes int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("音频过大，请控制在 %d MB 以内", maxBytes>>20)
	}
	return data, nil
}

func convertWithFFmpeg(ctx context.Context, payload []byte) ([]byte, error) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		return nil, fmt.Errorf("未找到 ffmpeg")
	}
	dir, err := os.MkdirTemp("", "doubao-asr-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	input := filepath.Join(dir, "input.bin")
	output := filepath.Join(dir, "output.wav")
	if err := os.WriteFile(input, payload, 0o600); err != nil {
		return nil, err
	}
	cmdCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(cmdCtx, ffmpeg, "-y", "-v", "error", "-i", input, "-ar", "16000", "-ac", "1", "-acodec", "pcm_s16le", output)
	if out, err := cmd.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("ffmpeg: %s: %w", truncate(string(out), 300), err)
	}
	data, err := readFileBounded(output, maxAudioBytes)
	if err != nil {
		return nil, err
	}
	return data, nil
}

func cleanupTemp(path string) {
	if path != "" {
		_ = os.Remove(path)
	}
}

func roundDuration(v float64) float64 {
	return float64(int(v*100+0.5)) / 100
}
