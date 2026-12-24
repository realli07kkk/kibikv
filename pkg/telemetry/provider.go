package telemetry

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/realli07kkk/kibikv/pkg/utils"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploggrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploghttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetricgrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/log"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/metric/noop"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
)

const scope = "github.com/realli07kkk/kibikv"
const timeout = 2 * time.Second

type Provider struct {
	cluster    bool
	instance   string
	cfg        *settings
	signals    map[string]*exportHealth
	logger     log.Logger
	tracer     trace.Tracer
	meter      metric.Meter
	operations metric.Float64Histogram
	requests   metric.Float64Histogram
	closeOnce  sync.Once
	shutdown   []func(context.Context) error
}

// Open 默认返回 nil。构造导出器不探测远端，Collector 故障不改变服务就绪条件。
func Open(component, product string, collect func(*Snapshot)) (*Provider, error) {
	return open(component, product, "", 0, uuid.NewString(), collect)
}

// OpenCluster 只采集本集群的控制面与导出器指标。进程级采样由 CoreNode 独占。
func (p *Provider) OpenCluster(product, id string, generation uint64, collect func(*Snapshot)) (*Provider, error) {
	if p == nil {
		return nil, nil
	}
	return open("core", product, id, generation, p.instance, collect)
}

func open(component, product, id string, generation uint64, instance string, collect func(*Snapshot)) (*Provider, error) {
	cfg, err := load(component)
	if cfg == nil || err != nil {
		return nil, err
	}
	attrs := []attribute.KeyValue{
		attribute.String("service.name", "kibikv-"+component),
		attribute.String("service.instance.id", instance),
		attribute.String("service.version", utils.Version),
		attribute.String("kibikv.component", component),
	}
	if product != "" {
		attrs = append(attrs, attribute.String("kibikv.product", product))
	}
	if id != "" {
		attrs = append(attrs, attribute.String("kibikv.cluster.id", id), attribute.String("kibikv.cluster.generation", fmt.Sprint(generation)))
	}
	res := resource.NewSchemaless(attrs...)
	p := &Provider{instance: instance, cluster: id != "", cfg: cfg, meter: noop.NewMeterProvider().Meter(scope)}
	metrics := new(exportHealth)
	logs := &exportHealth{capacity: logCapacity}
	traces := &exportHealth{capacity: traceCapacity}
	p.signals = make(map[string]*exportHealth, 3)
	if cfg.metrics.endpoint != "" {
		p.signals["metrics"] = metrics
	}
	if cfg.logs.endpoint != "" {
		p.signals["logs"] = logs
	}
	if cfg.traces.endpoint != "" {
		p.signals["traces"] = traces
	}
	var process processSample
	sample := func(m *Snapshot) {
		if !p.cluster {
			process.collect(m)
		}
		metrics.collect(m, "metrics")
		if cfg.logs.endpoint != "" {
			logs.collect(m, "logs")
		}
		if cfg.traces.endpoint != "" {
			traces.collect(m, "traces")
		}
		if collect != nil {
			collect(m)
		}
	}
	ctx := context.Background()
	if d := cfg.metrics; d.endpoint != "" {
		var ex sdkmetric.Exporter
		if d.protocol == "grpc" {
			ex, err = otlpmetricgrpc.New(ctx, otlpmetricgrpc.WithEndpointURL(d.endpoint), otlpmetricgrpc.WithTimeout(timeout))
		} else {
			ex, err = otlpmetrichttp.New(ctx, otlpmetrichttp.WithEndpointURL(d.endpoint), otlpmetrichttp.WithTimeout(timeout))
		}
		if err != nil {
			return nil, fmt.Errorf("cannot initialize OTLP metrics exporter")
		}
		reader := sdkmetric.NewPeriodicReader(metricExporter{ex, metrics}, sdkmetric.WithInterval(cfg.interval), sdkmetric.WithTimeout(timeout), sdkmetric.WithProducer(&producer{cluster: p.cluster, start: time.Now(), collect: sample}))
		mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader), sdkmetric.WithResource(res), sdkmetric.WithCardinalityLimit(2048))
		p.meter = mp.Meter(scope)
		p.shutdown = append(p.shutdown, mp.Shutdown)
	}
	if d := cfg.traces; d.endpoint != "" {
		var ex sdktrace.SpanExporter
		if d.protocol == "grpc" {
			ex, err = otlptracegrpc.New(ctx, otlptracegrpc.WithEndpointURL(d.endpoint), otlptracegrpc.WithTimeout(timeout))
		} else {
			ex, err = otlptracehttp.New(ctx, otlptracehttp.WithEndpointURL(d.endpoint), otlptracehttp.WithTimeout(timeout))
		}
		if err != nil {
			p.Close()
			return nil, fmt.Errorf("cannot initialize OTLP trace exporter")
		}
		batch := sdktrace.NewBatchSpanProcessor(spanExporter{ex, traces}, sdktrace.WithMaxQueueSize(traceCapacity), sdktrace.WithBatchTimeout(time.Second), sdktrace.WithExportTimeout(timeout))
		tp := sdktrace.NewTracerProvider(sdktrace.WithResource(res), sdktrace.WithSpanProcessor(spanProcessor{batch, traces}))
		p.tracer = tp.Tracer(scope)
		p.shutdown = append(p.shutdown, tp.Shutdown)
	}
	if d := cfg.logs; d.endpoint != "" {
		var ex sdklog.Exporter
		if d.protocol == "grpc" {
			ex, err = otlploggrpc.New(ctx, otlploggrpc.WithEndpointURL(d.endpoint), otlploggrpc.WithTimeout(timeout))
		} else {
			ex, err = otlploghttp.New(ctx, otlploghttp.WithEndpointURL(d.endpoint), otlploghttp.WithTimeout(timeout))
		}
		if err != nil {
			p.Close()
			return nil, fmt.Errorf("cannot initialize OTLP log exporter")
		}
		batch := sdklog.NewBatchProcessor(logExporter{ex, logs}, sdklog.WithMaxQueueSize(logCapacity), sdklog.WithExportInterval(time.Second), sdklog.WithExportTimeout(timeout))
		lp := sdklog.NewLoggerProvider(sdklog.WithResource(res), sdklog.WithProcessor(logProcessor{batch, logs}))
		p.logger = lp.Logger(scope)
		p.shutdown = append(p.shutdown, lp.Shutdown)
	}
	p.operations = p.Duration("kibikv_operation_duration_seconds")
	p.requests = p.Duration("kibikv_http_request_duration_seconds")
	if !p.cluster {
		p.Event(ctx, "process.started", false)
	}
	return p, nil
}

func (p *Provider) MetricsEnabled() bool { return p != nil && p.cfg.metrics.endpoint != "" }
func (p *Provider) SampleEvery() int {
	if p == nil {
		return 0
	}
	return p.cfg.sampleEvery
}
func (p *Provider) Interval() time.Duration { return p.cfg.interval }

// 各信号并行做有界的最后一次导出。正常退出和初始化失败均可重复调用。
func (p *Provider) Close() {
	if p == nil {
		return
	}
	p.closeOnce.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		if !p.cluster {
			p.Event(ctx, "process.stopped", false)
		}
		var wg sync.WaitGroup
		for _, shutdown := range p.shutdown {
			wg.Go(func() { _ = shutdown(ctx) })
		}
		wg.Wait()
	})
}

// Event 只接受固定事件名与经过筛选的字段，不转发可能含凭据的业务日志正文。
func (p *Provider) Event(ctx context.Context, name string, failed bool, fields ...attribute.KeyValue) {
	if p == nil || p.logger == nil {
		return
	}
	var r log.Record
	r.SetTimestamp(time.Now())
	r.SetBody(attribute.StringValue(name))
	r.SetSeverity(log.SeverityInfo)
	if failed {
		r.SetSeverity(log.SeverityError)
	}
	r.AddAttributes(fields...)
	p.logger.Emit(ctx, r)
}

// Duration 固定使用秒和显式分桶，使多个实例的延迟直方图可以聚合。
func (p *Provider) Duration(name string) metric.Float64Histogram {
	h, err := p.meter.Float64Histogram(name, metric.WithUnit("s"), metric.WithExplicitBucketBoundaries(durationBounds[:]...))
	if err != nil {
		panic(err)
	}
	return h
}
