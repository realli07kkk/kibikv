package writer

import (
	"context"
	"github.com/realli07kkk/kibikv/pkg/shake/entry"
	"github.com/realli07kkk/kibikv/pkg/shake/status"
)

type Writer interface {
	status.Statusable
	Write(entry *entry.Entry)
	StartWrite(ctx context.Context) (ch chan *entry.Entry)
	Close()
}
