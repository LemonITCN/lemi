//go:build windows

package main

// ignoreSIGPIPE Windows 没有 SIGPIPE：管道断开时写操作直接返回错误。
func ignoreSIGPIPE() {}
