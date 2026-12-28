package main

import (
	"encoding/binary"
	"fmt"
)

type protoField struct {
	number int
	wire   int
	bytes  []byte
	varint uint64
}

func appendVarint(dst []byte, value uint64) []byte {
	buf := make([]byte, binary.MaxVarintLen64)
	n := binary.PutUvarint(buf, value)
	return append(dst, buf[:n]...)
}

func appendStringField(dst []byte, number int, value string) []byte {
	if value == "" {
		return dst
	}
	return appendBytesField(dst, number, []byte(value))
}

func appendBytesField(dst []byte, number int, value []byte) []byte {
	if len(value) == 0 {
		return dst
	}
	dst = appendVarint(dst, uint64(number<<3)|2)
	dst = appendVarint(dst, uint64(len(value)))
	return append(dst, value...)
}

func appendVarintField(dst []byte, number int, value uint64) []byte {
	if value == 0 {
		return dst
	}
	dst = appendVarint(dst, uint64(number<<3)|0)
	return appendVarint(dst, value)
}

func encodeRequest(appKey, service, method, payload, requestID string) []byte {
	var b []byte
	b = appendStringField(b, 2, appKey)
	b = appendStringField(b, 3, service)
	b = appendStringField(b, 5, method)
	b = appendStringField(b, 6, payload)
	b = appendStringField(b, 8, requestID)
	return b
}

func encodeAudio(appKey, service, requestID string, audio []byte, state int) []byte {
	var b []byte
	b = appendStringField(b, 2, appKey)
	b = appendStringField(b, 3, service)
	b = appendBytesField(b, 7, audio)
	b = appendStringField(b, 8, requestID)
	b = appendVarintField(b, 9, uint64(state))
	return b
}

func decodeFields(data []byte) ([]protoField, error) {
	var fields []protoField
	offset := 0
	for offset < len(data) {
		tag, n, err := readVarint(data, offset)
		if err != nil {
			return nil, err
		}
		offset = n
		number := int(tag >> 3)
		wire := int(tag & 7)
		if number == 0 {
			return nil, fmt.Errorf("proto: invalid field number 0")
		}
		f := protoField{number: number, wire: wire}
		switch wire {
		case 0:
			value, next, err := readVarint(data, offset)
			if err != nil {
				return nil, err
			}
			offset = next
			f.varint = value
		case 1:
			if offset+8 > len(data) {
				return nil, fmt.Errorf("proto: truncated fixed64")
			}
			f.bytes = data[offset : offset+8]
			offset += 8
		case 2:
			length, next, err := readVarint(data, offset)
			if err != nil {
				return nil, err
			}
			offset = next
			if length > uint64(len(data)-offset) {
				return nil, fmt.Errorf("proto: truncated length-delimited field")
			}
			f.bytes = append([]byte(nil), data[offset:offset+int(length)]...)
			offset += int(length)
		case 5:
			if offset+4 > len(data) {
				return nil, fmt.Errorf("proto: truncated fixed32")
			}
			f.bytes = data[offset : offset+4]
			offset += 4
		default:
			return nil, fmt.Errorf("proto: unsupported wire type %d", wire)
		}
		fields = append(fields, f)
	}
	return fields, nil
}

func readVarint(data []byte, offset int) (uint64, int, error) {
	var value uint64
	for shift := uint(0); shift < 64; shift += 7 {
		if offset >= len(data) {
			return 0, offset, fmt.Errorf("proto: truncated varint")
		}
		b := data[offset]
		offset++
		if b < 0x80 {
			return value | uint64(b)<<shift, offset, nil
		}
		value |= uint64(b&0x7f) << shift
	}
	return 0, offset, fmt.Errorf("proto: varint too long")
}

type asrResponse struct {
	MessageType   string
	StatusCode    int64
	StatusMessage string
	ResultJSON    string
}

func decodeResponse(data []byte) (asrResponse, error) {
	fields, err := decodeFields(data)
	if err != nil {
		return asrResponse{}, err
	}
	var resp asrResponse
	for _, f := range fields {
		switch f.number {
		case 4:
			resp.MessageType = string(f.bytes)
		case 5:
			resp.StatusCode = int64(f.varint)
		case 6:
			resp.StatusMessage = string(f.bytes)
		case 7:
			resp.ResultJSON = string(f.bytes)
		}
	}
	return resp, nil
}
