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

// wailsEventsEmitData: 带数据的事件 (剪贴板检测结果等)。
func wailsEventsEmitData(event string, data ...interface{}) {
	if appCtx != nil {
		runtime.EventsEmit(appCtx, event, data...)
	}
}

var appCtx context.Context
