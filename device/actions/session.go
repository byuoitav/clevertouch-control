package actions

import (
	"fmt"
	"log"
	"sync"
	"time"
)

const startupTimeout = 5 * time.Minute
const probeInterval = 2 * time.Second
const powerRetryInterval = 15 * time.Second

var sessions sync.Map

// A per-display lock owns state and wire traffic, including background work.
type session struct {
	mu             sync.Mutex
	address        string
	wire           func(string, []byte) ([]byte, error)
	power          string
	starting       bool
	deadline       time.Time
	nextPowerRetry time.Time
	powerRetries   int
	pending        map[byte][]byte
	cached         map[byte][]byte
	worker         bool
}

func sessionFor(address string) *session {
	s := &session{address: address, wire: exchange, pending: make(map[byte][]byte), cached: make(map[byte][]byte)}
	actual, _ := sessions.LoadOrStore(address, s)
	return actual.(*session)
}

func sendCommand(address string, cmd []byte) ([]byte, error) {
	s := sessionFor(address)
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.command(cmd)
}

func frame(kind, key byte, value string) []byte {
	return []byte(fmt.Sprintf(":01%c%c%s\r", kind, key, value))
}

func (s *session) probe() error {
	resp, err := s.wire(s.address, frame('G', '0', "000"))
	if err != nil {
		return err
	}
	switch string(resp[5:8]) {
	case "000", "001":
		s.power = "on" // Backlight off is not standby.
	case "002":
		s.power = "standby"
	default:
		return fmt.Errorf("unknown power response %q", resp)
	}
	s.cached['0'] = resp
	return nil
}

func (s *session) expire(now time.Time) bool {
	if s.deadline.IsZero() || now.Before(s.deadline) {
		return false
	}
	log.Printf("clevertouch %s: startup/deferred commands expired (%d pending)", s.address, len(s.pending))
	s.starting = false
	s.pending = make(map[byte][]byte)
	s.cached = make(map[byte][]byte)
	s.power = ""
	s.deadline = time.Time{}
	return true
}

func (s *session) startWork() {
	if s.deadline.IsZero() {
		s.deadline = time.Now().Add(startupTimeout)
	}
	if s.worker {
		return
	}
	s.worker = true
	go func() {
		ticker := time.NewTicker(probeInterval)
		defer ticker.Stop()
		for range ticker.C {
			s.mu.Lock()
			s.advance(time.Now())
			if !s.starting && len(s.pending) == 0 {
				s.worker = false
				s.deadline = time.Time{}
				s.mu.Unlock()
				return
			}
			s.mu.Unlock()
		}
	}()
}

// advance runs independently of HTTP requests. Latest values replace older ones.
func (s *session) advance(now time.Time) {
	if s.expire(now) || (!s.starting && len(s.pending) == 0) {
		return
	}
	if err := s.probe(); err != nil {
		log.Printf("clevertouch %s: power probe: %v", s.address, err)
		return
	}
	if s.power != "on" {
		if s.starting && s.powerRetries < 3 && !now.Before(s.nextPowerRetry) {
			s.powerRetries++
			s.nextPowerRetry = now.Add(powerRetryInterval)
			if _, err := s.wire(s.address, frame('S', '0', "003")); err != nil {
				log.Printf("clevertouch %s: retry power on: %v", s.address, err)
			}
		}
		return
	}
	// Power can respond before input/audio control is ready. Retain rejected sets.
	for _, key := range []byte{':', '8', '9', '0'} {
		cmd, ok := s.pending[key]
		if !ok {
			continue
		}
		if _, err := s.wire(s.address, cmd); err != nil {
			log.Printf("clevertouch %s: deferred command %q: %v", s.address, cmd, err)
			return
		}
		s.cached[key] = frame('r', key, string(cmd[5:8]))
		delete(s.pending, key)
		log.Printf("clevertouch %s: applied deferred command %q", s.address, cmd)
	}
	s.starting = false
}

func (s *session) synthetic(key byte) []byte {
	if cmd, ok := s.pending[key]; ok {
		return frame('r', key, string(cmd[5:8]))
	}
	if resp, ok := s.cached[key]; ok {
		return append([]byte(nil), resp...)
	}
	value := "000"
	if key == ':' {
		value = "001"
	}
	return frame('r', key, value)
}

func (s *session) command(cmd []byte) ([]byte, error) {
	s.expire(time.Now())
	key, value := cmd[4], string(cmd[5:8])
	isPowerSet := cmd[3] == 'S' && key == '0' && (value == "002" || value == "003")
	if isPowerSet {
		if value == "003" && s.starting {
			return []byte("401+\r"), nil
		}
		if value == "002" {
			// Cancel old intent even if power-off is rejected during startup.
			s.starting = false
			s.pending = make(map[byte][]byte)
			s.cached = make(map[byte][]byte)
			s.deadline = time.Time{}
			s.power = ""
		}
		resp, err := s.wire(s.address, cmd)
		if value == "002" {
			if err == nil {
				s.power = "standby"
			}
			return resp, err
		}
		// Power-on may drop the connection during boot. Recovery is bounded.
		s.starting = true
		s.powerRetries = 0
		s.nextPowerRetry = time.Now().Add(powerRetryInterval)
		s.startWork()
		if err != nil {
			log.Printf("clevertouch %s: power-on accepted for retry: %v", s.address, err)
		}
		return []byte("401+\r"), nil
	}
	if cmd[3] == 'G' && key == '0' {
		if s.starting {
			return frame('r', '0', "001"), nil
		}
		if err := s.probe(); err != nil {
			return nil, err
		}
		return s.cached['0'], nil
	}
	if s.power == "" && !s.starting {
		if err := s.probe(); err != nil {
			return nil, err
		}
	}
	if cmd[3] == 'S' {
		if s.starting || s.power != "on" || len(s.pending) > 0 {
			s.pending[key] = append([]byte(nil), cmd...)
			s.startWork()
			log.Printf("clevertouch %s: queued command %q", s.address, cmd)
			return []byte("401+\r"), nil
		}
		resp, err := s.wire(s.address, cmd)
		if err != nil {
			s.pending[key] = append([]byte(nil), cmd...)
			s.startWork()
			log.Printf("clevertouch %s: deferring command %q: %v", s.address, cmd, err)
			return []byte("401+\r"), nil
		}
		s.cached[key] = frame('r', key, value)
		return resp, nil
	}
	if s.starting || s.power != "on" || len(s.pending) > 0 {
		return s.synthetic(key), nil
	}
	resp, err := s.wire(s.address, cmd)
	if err == nil {
		s.cached[key] = resp
	}
	return resp, err
}
