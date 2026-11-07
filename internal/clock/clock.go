// Package clock 统一时间戳格式。
//
// 为什么不用 time.RFC3339：它输出秒级精度（2026-11-07T06:04:54Z），
// 而 Node 版写入的是毫秒精度（2026-11-07T06:04:54.291Z）。
// 两种格式混在一列里，字符串排序会失真——按时间倒序查发布记录时顺序就乱了。
// 所以这里固定为「毫秒 + 字面 Z」，与历史数据完全一致。
package clock

import "time"

const layout = "2006-01-02T15:04:05.000Z"

// Now 返回当前时刻的 ISO 字符串（UTC，毫秒精度）。
func Now() string {
	return time.Now().UTC().Format(layout)
}

// Format 按统一格式序列化。
func Format(t time.Time) string {
	return t.UTC().Format(layout)
}

// Parse 解析统一格式；也容忍 RFC3339 与无毫秒的变体，避免历史数据解析失败。
func Parse(s string) (time.Time, error) {
	if t, err := time.Parse(layout, s); err == nil {
		return t, nil
	}
	return time.Parse(time.RFC3339Nano, s)
}

// After 判断 s 表示的时刻是否晚于 now（s 为空或无法解析时返回 false）。
func After(s string, now time.Time) bool {
	t, err := Parse(s)
	if err != nil {
		return false
	}
	return t.After(now)
}
