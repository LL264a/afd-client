//go:build !windows

package main

// afdproto_other.go — 非 Windows 平台的 afd:// 协议注册 stub。
// URL 协议唤起是 Windows 专属; 其它平台没有系统级注册入口, 空转即可
// (解析逻辑 afdproto.go 平台无关, 但不会有人能触发)。

func registerAfdProtocol() error { return nil }
