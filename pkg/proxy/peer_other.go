//go:build !linux && !darwin

package proxy

// 正式发布平台外仍由连接关闭、会话终止、超时和拓扑撤销负责回收。
func peerClosed(fd int) bool { return false }
