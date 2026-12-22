// Package telemetry 为各组件建立独立的 OpenTelemetry 管道，不替换进程全局 Provider。
package telemetry

import (
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

type destination struct {
	protocol, endpoint string
}

type settings struct {
	metrics, logs, traces destination
	interval              time.Duration
	sampleEvery           int
}

func enabled(key string) (bool, error) {
	v := os.Getenv(key)
	if v == "" {
		return false, nil
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return false, fmt.Errorf("%s must be true or false", key)
	}
	return b, nil
}

func setting(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func target(signal string) (destination, error) {
	prefix := "OTEL_EXPORTER_OTLP_" + signal + "_"
	mode := "OTEL_" + signal + "_EXPORTER"
	switch setting(mode, "otlp") {
	case "none":
		return destination{}, nil
	case "otlp":
	default:
		return destination{}, fmt.Errorf("%s must be otlp or none", mode)
	}
	protocol := setting(prefix+"PROTOCOL", setting("OTEL_EXPORTER_OTLP_PROTOCOL", "grpc"))
	local := "http://127.0.0.1:4317"
	switch protocol {
	case "grpc":
	case "http/protobuf":
		local = "http://127.0.0.1:4318"
	default:
		return destination{}, fmt.Errorf("%s protocol must be grpc or http/protobuf", signal)
	}
	raw := os.Getenv(prefix + "ENDPOINT")
	if raw == "" {
		raw = setting("OTEL_EXPORTER_OTLP_ENDPOINT", local)
		if protocol == "http/protobuf" {
			raw = strings.TrimRight(raw, "/") + "/v1/" + strings.ToLower(signal)
		}
	}
	u, err := url.Parse(raw)
	// 错误信息不能带配置值，避免 URL 中误填的认证信息出现在启动日志。
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || (protocol == "grpc" && u.Path != "" && u.Path != "/") {
		return destination{}, fmt.Errorf("invalid OTLP %s endpoint, use http(s) URL without credentials or query", signal)
	}
	return destination{protocol, raw}, nil
}

func load(component string) (*settings, error) {
	on, err := enabled("KIBIKV_OTEL_ENABLED")
	if !on || err != nil {
		return nil, err
	}
	off, err := enabled("OTEL_SDK_DISABLED")
	if off || err != nil {
		return nil, err
	}
	cfg := new(settings)
	if cfg.metrics, err = target("METRICS"); err != nil {
		return nil, err
	}
	if cfg.traces, err = target("TRACES"); err != nil {
		return nil, err
	}
	if cfg.logs, err = target("LOGS"); err != nil {
		return nil, err
	}
	if cfg.metrics.endpoint == "" && cfg.traces.endpoint == "" && cfg.logs.endpoint == "" {
		return nil, nil
	}
	if cfg.metrics.endpoint != "" {
		ms, err := strconv.Atoi(setting("OTEL_METRIC_EXPORT_INTERVAL", "15000"))
		if err != nil || ms < 1000 || ms > 3600000 {
			return nil, fmt.Errorf("OTEL_METRIC_EXPORT_INTERVAL must be 1000..3600000 ms")
		}
		cfg.interval = time.Duration(ms) * time.Millisecond
	}
	if component == "proxy" {
		n, err := strconv.Atoi(setting("KIBIKV_OTEL_SAMPLE_EVERY", "100"))
		if err != nil || n < 0 || n > 1000000 {
			return nil, fmt.Errorf("KIBIKV_OTEL_SAMPLE_EVERY must be 0..1000000")
		}
		cfg.sampleEvery = n
	}
	return cfg, nil
}
