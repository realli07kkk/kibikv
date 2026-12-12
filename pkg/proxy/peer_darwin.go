package proxy

import "golang.org/x/sys/unix"

func peerClosed(fd int) bool {
	// 即使 FIN 前还有未读数据，TCP 状态也能反映对端关闭。常量见 netinet/tcp_fsm.h。
	const established = 4
	info, err := unix.GetsockoptTCPConnectionInfo(fd, unix.IPPROTO_TCP, unix.TCP_CONNECTION_INFO)
	if err == nil {
		return info.State != established
	}
	var b [1]byte
	n, _, e := unix.Recvfrom(fd, b[:], unix.MSG_PEEK|unix.MSG_DONTWAIT)
	return e == nil && n == 0 || e == unix.ECONNRESET
}
