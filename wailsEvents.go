package main

// wailsEvents.go — 会话事件广播 (前端 WailsEvents 监听)。

import (
	"context"

	"github.com/wailsapp/wails/v2/pkg/runtime"
)

func wailsEventsEmit(event string) {
	if appCtx != nil {
		runtime.EventsEmit(appCtx, event)
	}
}

var appCtx context.Context
