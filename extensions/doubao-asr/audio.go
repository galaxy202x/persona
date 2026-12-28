package main

import (
	"encoding/binary"
	"fmt"
	"math"
)

// decodeAudio converts WAV and raw PCM payloads into 16 kHz mono PCM16.
// WAV input supports PCM and IEEE float; non-PCM containers are left to the
// optional ffmpeg preprocessing step.
func decodeAudio(payload []byte, format string) ([]byte, error) {
	if format == "pcm" {
		if len(payload)%2 != 0 {
			return nil, fmt.Errorf("PCM 长度不是偶数，需要 16-bit little-endian")
		}
		return convertPCM(payload, 16000, 1, 16)
	}
	if format == "wav" || isWAV(payload) {
		pcm, rate, channels, bits, err := decodeWAV(payload)
		if err != nil {
			return nil, err
		}
		return convertPCM(pcm, rate, channels, bits)
	}
	if format != "auto" {
		return nil, fmt.Errorf("不支持的 format=%q", format)
	}
	return nil, fmt.Errorf("不是 WAV/PCM 数据；请先用 ffmpeg 转成 16kHz 单声道 WAV，或传 format=pcm")
}

func isWAV(b []byte) bool {
	return len(b) >= 12 && string(b[0:4]) == "RIFF" && string(b[8:12]) == "WAVE"
}

type wavFormat struct {
	format   uint16
	channels uint16
	rate     uint32
	bits     uint16
}

func decodeWAV(b []byte) ([]byte, int, int, int, error) {
	if !isWAV(b) {
		return nil, 0, 0, 0, fmt.Errorf("不是 RIFF/WAVE 文件")
	}
	offset := 12
	var format wavFormat
	var data []byte
	for offset+8 <= len(b) {
		id := string(b[offset : offset+4])
		size := binary.LittleEndian.Uint32(b[offset+4 : offset+8])
		start := offset + 8
		end := start + int(size)
		if end > len(b) {
			return nil, 0, 0, 0, fmt.Errorf("WAV chunk %q 越界", id)
		}
		switch id {
		case "fmt ":
			if size < 16 {
				return nil, 0, 0, 0, fmt.Errorf("WAV fmt 块过短")
			}
			format = wavFormat{
				format:   binary.LittleEndian.Uint16(b[start : start+2]),
				channels: binary.LittleEndian.Uint16(b[start+2 : start+4]),
				rate:     binary.LittleEndian.Uint32(b[start+4 : start+8]),
				bits:     binary.LittleEndian.Uint16(b[start+14 : start+16]),
			}
		case "data":
			data = append([]byte(nil), b[start:end]...)
		}
		offset = end + int(size%2)
	}
	if format.channels == 0 || format.rate == 0 || format.bits == 0 {
		return nil, 0, 0, 0, fmt.Errorf("WAV 缺少有效 fmt 块")
	}
	if data == nil {
		return nil, 0, 0, 0, fmt.Errorf("WAV 缺少 data 块")
	}
	switch format.format {
	case 1:
		if format.bits != 16 {
			return nil, 0, 0, 0, fmt.Errorf("暂只支持 16-bit PCM WAV，当前 %d-bit", format.bits)
		}
	case 3:
		if format.bits != 32 {
			return nil, 0, 0, 0, fmt.Errorf("暂只支持 32-bit float WAV，当前 %d-bit", format.bits)
		}
		data = floatToPCM16(data)
		format.bits = 16
	default:
		return nil, 0, 0, 0, fmt.Errorf("暂不支持 WAV 编码格式 %d", format.format)
	}
	return data, int(format.rate), int(format.channels), int(format.bits), nil
}

func floatToPCM16(data []byte) []byte {
	out := make([]byte, len(data)/4*2)
	for i := 0; i+4 <= len(data); i += 4 {
		f := math.Float32frombits(binary.LittleEndian.Uint32(data[i : i+4]))
		if f > 1 {
			f = 1
		} else if f < -1 {
			f = -1
		}
		v := int16(math.Round(float64(f) * 32767))
		binary.LittleEndian.PutUint16(out[i/2:i/2+2], uint16(v))
	}
	return out
}

func convertPCM(pcm []byte, rate, channels, bits int) ([]byte, error) {
	if bits != 16 {
		return nil, fmt.Errorf("暂只支持 16-bit PCM，当前 %d-bit", bits)
	}
	if channels < 1 {
		return nil, fmt.Errorf("声道数无效: %d", channels)
	}
	frameBytes := channels * 2
	if len(pcm)%frameBytes != 0 {
		return nil, fmt.Errorf("PCM 数据长度不是帧大小 %d 的整数倍", frameBytes)
	}
	frames := len(pcm) / frameBytes
	if channels == 1 && rate == 16000 {
		return pcm, nil
	}
	mono := downmix(pcm, channels)
	if rate == 16000 {
		return mono, nil
	}
	if rate <= 0 {
		return nil, fmt.Errorf("采样率无效: %d", rate)
	}
	return resampleLinear(mono, rate, 16000, frames), nil
}

func downmix(pcm []byte, channels int) []byte {
	if channels == 1 {
		return pcm
	}
	frames := len(pcm) / (channels * 2)
	out := make([]byte, frames*2)
	for i := 0; i < frames; i++ {
		var sum int32
		for ch := 0; ch < channels; ch++ {
			sample := int16(binary.LittleEndian.Uint16(pcm[(i*channels+ch)*2:]))
			sum += int32(sample)
		}
		avg := sum / int32(channels)
		binary.LittleEndian.PutUint16(out[i*2:], uint16(avg))
	}
	return out
}

func resampleLinear(pcm []byte, sourceRate, targetRate, sourceFrames int) []byte {
	if sourceFrames == 0 {
		return pcm
	}
	targetFrames := int(float64(sourceFrames) * float64(targetRate) / float64(sourceRate))
	if targetFrames < 1 {
		targetFrames = 1
	}
	out := make([]byte, targetFrames*2)
	for i := 0; i < targetFrames; i++ {
		pos := float64(i) * float64(sourceRate) / float64(targetRate)
		index := int(pos)
		if index >= sourceFrames-1 {
			index = sourceFrames - 1
		}
		frac := pos - float64(index)
		a := int16(binary.LittleEndian.Uint16(pcm[index*2:]))
		b := int16(binary.LittleEndian.Uint16(pcm[minInt(index+1, sourceFrames-1)*2:]))
		v := float64(a) + (float64(b)-float64(a))*frac
		if v > 32767 {
			v = 32767
		} else if v < -32768 {
			v = -32768
		}
		binary.LittleEndian.PutUint16(out[i*2:], uint16(int16(math.Round(v))))
	}
	return out
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func durationSeconds(pcm16kMono []byte) float64 {
	return float64(len(pcm16kMono)) / (16000 * 2)
}
