package domain

import (
	"mime"
	"strconv"
	"strings"
)

// FeishuUndownloadedFileNotice renders file metadata without provider resource
// keys. The same hint serves live messages and listening context.
func FeishuUndownloadedFileNotice(resources []map[string]any) string {
	const maxFiles = 8
	var files []string
	count := 0
	for _, item := range resources {
		if item["type"] != "file" {
			continue
		}
		count++
		if len(files) == maxFiles {
			continue
		}
		name, _ := item["file_name"].(string)
		name = strings.Join(strings.Fields(name), " ")
		if runes := []rune(name); len(runes) > 120 {
			name = string(runes[:119]) + "…"
		}
		if name == "" {
			name = "未提供文件名"
		}
		kind, _ := item["mime_type"].(string)
		kind, _, _ = mime.ParseMediaType(kind)
		if !strings.Contains(kind, "/") || len(kind) > 100 {
			kind = "file"
		}
		details := name + "（类型 " + kind
		var size string
		switch value := item["size"].(type) {
		case string:
			size = value
		case float64:
			size = strconv.FormatFloat(value, 'f', -1, 64)
		}
		if bytes, err := strconv.ParseInt(size, 10, 64); err == nil && bytes >= 0 {
			details += "，大小 " + strconv.FormatInt(bytes, 10) + " 字节"
		}
		files = append(files, details+"）")
	}
	if count == 0 {
		return ""
	}
	notice := "包含未自动下载的飞书文件：" + strings.Join(files, "、")
	if count > maxFiles {
		notice += "，另有 " + strconv.Itoa(count-maxFiles) + " 个文件"
	}
	return notice
}
