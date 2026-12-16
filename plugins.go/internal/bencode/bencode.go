package bencode

import (
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
)

// ExtractInfoHash parses a .torrent file and computes its lowercase SHA-1 info_hash.
func ExtractInfoHash(data []byte) (string, string, error) {
	if len(data) == 0 || data[0] != 'd' {
		return "", "", errors.New("不是有效的 bencode 字典种子文件")
	}
	pos := 1
	var infoBytes []byte
	var name string
	for pos < len(data) && data[pos] != 'e' {
		key, next, err := parseString(data, pos)
		if err != nil {
			return "", "", err
		}
		pos = next
		valStart := pos
		valEnd, err := skipValue(data, pos)
		if err != nil {
			return "", "", err
		}
		if key == "info" {
			infoBytes = data[valStart:valEnd]
			name = extractInfoName(infoBytes)
		}
		pos = valEnd
	}
	if len(infoBytes) == 0 {
		return "", "", errors.New("种子缺少 info 字典")
	}
	sum := sha1.Sum(infoBytes)
	return hex.EncodeToString(sum[:]), name, nil
}

func extractInfoName(info []byte) string {
	if len(info) == 0 || info[0] != 'd' {
		return ""
	}
	pos := 1
	var fallback string
	for pos < len(info) && info[pos] != 'e' {
		key, next, err := parseString(info, pos)
		if err != nil {
			return fallback
		}
		pos = next
		if key == "name.utf-8" {
			val, end, err := parseString(info, pos)
			if err == nil {
				return val
			}
			_ = end
		} else if key == "name" {
			if val, end, err := parseString(info, pos); err == nil {
				fallback = val
				pos = end
				continue
			}
		}
		end, err := skipValue(info, pos)
		if err != nil {
			return fallback
		}
		pos = end
	}
	return fallback
}

func parseString(data []byte, pos int) (string, int, error) {
	colon := pos
	for colon < len(data) && data[colon] != ':' {
		colon++
	}
	if colon >= len(data) {
		return "", pos, errors.New("bencode 字符串缺少冒号")
	}
	n, err := strconv.Atoi(string(data[pos:colon]))
	if err != nil || n < 0 {
		return "", pos, fmt.Errorf("无效字符串长度: %w", err)
	}
	start := colon + 1
	end := start + n
	if end > len(data) {
		return "", pos, errors.New("bencode 字符串越界")
	}
	return string(data[start:end]), end, nil
}

func skipValue(data []byte, pos int) (int, error) {
	if pos >= len(data) {
		return pos, errors.New("bencode 提前结束")
	}
	switch data[pos] {
	case 'i':
		end := pos + 1
		for end < len(data) && data[end] != 'e' {
			end++
		}
		if end >= len(data) {
			return pos, errors.New("bencode 整数未闭合")
		}
		return end + 1, nil
	case 'l':
		pos++
		for pos < len(data) && data[pos] != 'e' {
			var err error
			pos, err = skipValue(data, pos)
			if err != nil {
				return pos, err
			}
		}
		if pos >= len(data) {
			return pos, errors.New("bencode 列表未闭合")
		}
		return pos + 1, nil
	case 'd':
		pos++
		for pos < len(data) && data[pos] != 'e' {
			var err error
			_, pos, err = parseString(data, pos)
			if err != nil {
				return pos, err
			}
			pos, err = skipValue(data, pos)
			if err != nil {
				return pos, err
			}
		}
		if pos >= len(data) {
			return pos, errors.New("bencode 字典未闭合")
		}
		return pos + 1, nil
	default:
		if data[pos] >= '0' && data[pos] <= '9' {
			_, end, err := parseString(data, pos)
			return end, err
		}
		return pos, fmt.Errorf("非法 bencode 字节: %q", data[pos])
	}
}
