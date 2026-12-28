package main

import (
	"bytes"
	"encoding/binary"
	"testing"
)

func writeTestWAV(t *testing.T, pcm []byte, rate, channels int) []byte {
	t.Helper()
	var b bytes.Buffer
	_ = b.WriteByte('R')
	_ = b.WriteByte('I')
	_ = b.WriteByte('F')
	_ = b.WriteByte('F')
	_ = binary.Write(&b, binary.LittleEndian, uint32(36+len(pcm)))
	_, _ = b.WriteString("WAVE")
	_, _ = b.WriteString("fmt ")
	_ = binary.Write(&b, binary.LittleEndian, uint32(16))
	_ = binary.Write(&b, binary.LittleEndian, uint16(1))
	_ = binary.Write(&b, binary.LittleEndian, uint16(channels))
	_ = binary.Write(&b, binary.LittleEndian, uint32(rate))
	_ = binary.Write(&b, binary.LittleEndian, uint32(rate*channels*2))
	_ = binary.Write(&b, binary.LittleEndian, uint16(channels*2))
	_ = binary.Write(&b, binary.LittleEndian, uint16(16))
	_, _ = b.WriteString("data")
	_ = binary.Write(&b, binary.LittleEndian, uint32(len(pcm)))
	_, _ = b.Write(pcm)
	return b.Bytes()
}

func TestDecodeWAVResamplesStereo(t *testing.T) {
	samples := []int16{100, 200, 300, 400}
	var pcm bytes.Buffer
	for _, s := range samples {
		_ = binary.Write(&pcm, binary.LittleEndian, s)
	}
	wav := writeTestWAV(t, pcm.Bytes(), 16000, 2)
	out, err := decodeAudio(wav, "auto")
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 4 {
		t.Fatalf("len = %d, want 4", len(out))
	}
	got := int16(binary.LittleEndian.Uint16(out[:2]))
	if got != 150 {
		t.Fatalf("downmix = %d, want 150", got)
	}
}

func TestDecodeWAVResamplesRate(t *testing.T) {
	var pcm bytes.Buffer
	for i := 0; i < 16000; i++ {
		_ = binary.Write(&pcm, binary.LittleEndian, int16(i%100))
	}
	wav := writeTestWAV(t, pcm.Bytes(), 8000, 1)
	out, err := decodeAudio(wav, "wav")
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 64000 {
		t.Fatalf("len = %d, want 64000 bytes", len(out))
	}
}

func TestRawPCMRejectsOddLength(t *testing.T) {
	if _, err := decodeAudio([]byte{1, 2, 3}, "pcm"); err == nil {
		t.Fatal("expected odd PCM error")
	}
}
