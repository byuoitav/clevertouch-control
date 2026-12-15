package actions

import (
	"bufio"
	"bytes"
	"fmt"
	"net"
	"time"
)

// exchange performs one bounded transaction through the TCP-to-RS-232 adapter.
func exchange(address string, cmd []byte) ([]byte, error) {
	conn, err := net.DialTimeout("tcp", net.JoinHostPort(address, "4999"), 3*time.Second)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		return nil, err
	}
	if _, err := conn.Write(cmd); err != nil {
		return nil, err
	}
	resp, err := bufio.NewReader(conn).ReadBytes('\r')
	if err != nil {
		return nil, fmt.Errorf("reading display response: %w", err)
	}
	return validateResponse(cmd, resp)
}

func validateResponse(cmd, resp []byte) ([]byte, error) {
	if bytes.Equal(resp, []byte("401-\r")) {
		return nil, fmt.Errorf("display rejected command %q", cmd)
	}
	if cmd[3] == 'S' {
		if !bytes.Equal(resp, []byte("401+\r")) {
			return nil, fmt.Errorf("unexpected set response %q", resp)
		}
	} else if len(resp) != 9 || !bytes.Equal(resp[:4], []byte(":01r")) || resp[4] != cmd[4] || resp[8] != '\r' {
		return nil, fmt.Errorf("unexpected status response %q", resp)
	}
	return resp, nil
}
