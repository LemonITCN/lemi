//go:build !darwin && !linux

package desktop

import "errors"

// exchangePaths 这个系统没有原子交换，调用方改用两次改名（第二步失败时改回去）。
func exchangePaths(a, b string) error { return errors.ErrUnsupported }
