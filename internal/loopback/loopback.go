// Package loopback은 서버가 루프백 밖에서 열리지 않게 주소를 검사한다.
package loopback

import (
	"fmt"
	"net"
	"strconv"
)

// Check는 호스트가 127.0.0.1이고 포트가 있는 주소만 통과시킨다.
func Check(hostport string) error {
	host, port, err := net.SplitHostPort(hostport)
	if err != nil {
		return fmt.Errorf("주소 %q: %w", hostport, err)
	}
	if host != "127.0.0.1" {
		return fmt.Errorf("주소 %q: 호스트는 127.0.0.1만 허용", hostport)
	}
	if _, err := strconv.ParseUint(port, 10, 16); err != nil {
		return fmt.Errorf("주소 %q: 포트 번호가 필요함", hostport)
	}
	return nil
}
