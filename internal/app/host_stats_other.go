//go:build !linux && !darwin

package app

// 未提供原生计数的平台保留缺测。
func sampleHost(string) map[string]int64 { return nil }
