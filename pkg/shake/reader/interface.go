package reader

import (
	"context"
	"github.com/realli07kkk/kibikv/pkg/shake/entry"
	"github.com/realli07kkk/kibikv/pkg/shake/status"
)

type Reader interface {
	status.Statusable
	StartRead(ctx context.Context) []chan *entry.Entry
}
