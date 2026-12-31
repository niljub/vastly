package session

import "net"

func netSplit(addr string) (string, int, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return "", 0, err
	}
	var p int
	for _, c := range port {
		p = p*10 + int(c-'0')
	}
	return host, p, nil
}
