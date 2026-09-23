package actions

import (
	"context"
	"fmt"
	"time"
)

type Power struct {
	Power string `json:"power"`
}
type Booted struct {
	Booted string `json:"booted"`
}

func SetPower(ctx context.Context, address string, on bool) error {
	value := "002"
	if on {
		value = "003"
	}
	_, err := sendCommand(address, frame('S', '0', value))
	return err
}

func GetPower(ctx context.Context, address string) (Power, error) {
	resp, err := sendCommand(address, frame('G', '0', "000"))
	if err != nil {
		return Power{}, err
	}
	switch string(resp[5:8]) {
	case "000", "001":
		return Power{Power: "on"}, nil
	case "002":
		return Power{Power: "standby"}, nil
	default:
		return Power{}, fmt.Errorf("unknown power response %q", resp)
	}
}

// Booted retains its existing response vocabulary and reflects actual power.
func GetBooted(ctx context.Context, address string) (Booted, error) {
	s := sessionFor(address)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.expire(time.Now())
	if s.starting {
		return Booted{Booted: "System Off"}, nil
	}
	if err := s.probe(); err != nil {
		return Booted{}, err
	}
	if s.power == "on" {
		return Booted{Booted: "System On"}, nil
	}
	return Booted{Booted: "System Off"}, nil
}
