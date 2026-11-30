//go:build !linux

package main

// dropRootInDocker 只在 Linux 容器里有意义。
func dropRootInDocker() error { return nil }
