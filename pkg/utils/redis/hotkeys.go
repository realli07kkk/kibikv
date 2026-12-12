package redis

import (
	"fmt"
	"strconv"
)

// ConfigValues 只读指定配置项，禁止空列表退化为读取全部配置。
func (c *Client) ConfigValues(names ...string) (map[string]string, error) {
	if len(names) == 0 {
		return nil, fmt.Errorf("missing config names")
	}
	args := []any{"GET"}
	for _, k := range names {
		args = append(args, k)
	}
	return replyStringMap(c.Do("CONFIG", args...))
}

type HotKey struct {
	Key []byte `json:"-"`
	DB  int
	QPS int
}

type HotKeys struct {
	TopK          int      `json:"top_k"`
	SamplePercent int      `json:"sample_percent"`
	WindowSeconds int      `json:"window_seconds"`
	Rows          []HotKey `json:"-"`
}

func (c *Client) HotKeys() (HotKeys, error) {
	var v HotKeys
	config, err := c.ConfigValues("hotkeys-top-k", "hotkeys-sampling-percentage", "hotkeys-window-seconds")
	if err != nil {
		return v, err
	}
	for name, dst := range map[string]*int{"hotkeys-top-k": &v.TopK, "hotkeys-sampling-percentage": &v.SamplePercent, "hotkeys-window-seconds": &v.WindowSeconds} {
		if *dst, err = strconv.Atoi(config[name]); err != nil || *dst < 0 {
			return v, fmt.Errorf("unsupported hotkeys configuration")
		}
	}
	if v.SamplePercent < 1 || v.SamplePercent > 100 || v.WindowSeconds < 1 {
		return v, fmt.Errorf("invalid hotkeys configuration")
	}
	if v.TopK == 0 {
		return v, nil
	}
	if v.TopK > 2048 {
		return v, fmt.Errorf("hotkeys-top-k exceeds diagnostic bound")
	}
	reply, err := c.Do("HOTKEYS", "GET")
	if err != nil {
		return v, err
	}
	v.Rows, err = parseHotKeys(reply, v.TopK)
	return v, err
}

// 使用 RESP2，内层 map 会返回交错的字段名和值。不可假定字段次序。
func parseHotKeys(reply any, limit int) ([]HotKey, error) {
	invalid := fmt.Errorf("invalid HOTKEYS reply")
	rows, err := replyValues(reply)
	if err != nil || len(rows) > limit {
		return nil, invalid
	}
	out := make([]HotKey, 0, len(rows))
	for _, row := range rows {
		fields, e := replyValues(row)
		if e != nil || len(fields) != 6 {
			return nil, invalid
		}
		var h HotKey
		var mask uint8
		for i := 0; i < len(fields); i += 2 {
			name, err := replyString(fields[i])
			if err != nil {
				return nil, invalid
			}
			switch name {
			case "db":
				mask |= 1
				h.DB, err = replyInt(fields[i+1])
			case "qps":
				mask |= 2
				h.QPS, err = replyInt(fields[i+1])
			case "key":
				mask |= 4
				var value string
				value, err = replyString(fields[i+1])
				h.Key = []byte(value)
			}
			if err != nil {
				return nil, invalid
			}
		}
		if mask != 7 || h.DB < 0 || h.QPS < 0 {
			return nil, invalid
		}
		out = append(out, h)
	}
	return out, nil
}
