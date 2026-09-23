package actions

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"testing"
	"time"
)

func testSession(wire func(string, []byte) ([]byte, error)) *session {
	// Advance explicitly so tests need neither a display nor real startup delays.
	return &session{wire: wire, pending: make(map[byte][]byte), cached: make(map[byte][]byte), worker: true}
}

func TestStartupCoalescesAndRetries(t *testing.T) {
	ready, rejectInput := false, true
	var sent []string
	s := testSession(func(_ string, cmd []byte) ([]byte, error) {
		sent = append(sent, string(cmd))
		if cmd[3] == 'G' {
			value := "002"
			if ready {
				value = "001"
			}
			return frame('r', '0', value), nil
		}
		if cmd[4] == ':' && rejectInput {
			return nil, errors.New("warming up")
		}
		return []byte("401+\r"), nil
	})
	for _, cmd := range [][]byte{
		frame('S', '0', "003"), frame('S', ':', "001"), frame('S', ':', "002"),
		frame('S', '8', "042"), frame('S', '9', "001"), frame('S', '0', "000"),
	} {
		if _, err := s.command(cmd); err != nil {
			t.Fatal(err)
		}
	}
	if len(sent) != 1 {
		t.Fatalf("sent commands during startup: %q", sent)
	}
	for key, value := range map[byte]string{'0': "001", ':': "002", '8': "042", '9': "001"} {
		resp, err := s.command(frame('G', key, "000"))
		if err != nil || string(resp) != string(frame('r', key, value)) {
			t.Fatalf("synthetic %c: %q, %v", key, resp, err)
		}
	}
	s.advance(time.Now())
	if len(s.pending) != 4 {
		t.Fatal("standby flushed pending commands")
	}
	ready = true
	s.advance(time.Now())
	if len(s.pending) != 4 || !s.starting {
		t.Fatal("rejected input was discarded")
	}
	rejectInput = false
	sent = nil
	s.advance(time.Now())
	want := []string{":01G0000\r", ":01S:002\r", ":01S8042\r", ":01S9001\r", ":01S0000\r"}
	if !reflect.DeepEqual(sent, want) {
		t.Fatalf("replay = %q, want %q", sent, want)
	}
	if s.starting || len(s.pending) != 0 {
		t.Fatal("startup did not finish")
	}
}

func TestDuplicatePowerAndCancellation(t *testing.T) {
	count := 0
	s := testSession(func(_ string, cmd []byte) ([]byte, error) { count++; return nil, errors.New("unavailable") })
	s.command(frame('S', '0', "003"))
	deadline := s.deadline
	s.command(frame('S', ':', "002"))
	s.command(frame('S', '0', "003"))
	if count != 1 || !s.deadline.Equal(deadline) {
		t.Fatal("duplicate power restarted startup")
	}
	if _, err := s.command(frame('S', '0', "002")); err == nil {
		t.Fatal("failed power-off must return error")
	}
	if s.starting || len(s.pending) != 0 || !s.deadline.IsZero() {
		t.Fatal("power-off did not cancel pending work")
	}
	s.advance(time.Now())
	if count != 2 {
		t.Fatal("cancelled work was retried")
	}
}

func TestRetryBudgetAndExpiry(t *testing.T) {
	sets := 0
	s := testSession(func(_ string, cmd []byte) ([]byte, error) {
		if cmd[3] == 'G' {
			return frame('r', '0', "002"), nil
		}
		sets++
		return []byte("401+\r"), nil
	})
	s.command(frame('S', '0', "003"))
	s.command(frame('S', '8', "030"))
	start := time.Now()
	for i := 1; i <= 5; i++ {
		s.advance(start.Add(time.Duration(i) * powerRetryInterval))
	}
	if sets != 4 {
		t.Fatalf("power attempts = %d, want initial + 3 retries", sets)
	}
	s.advance(s.deadline)
	if s.starting || len(s.pending) != 0 || s.power != "" {
		t.Fatal("expiry retained synthetic state")
	}
}

func TestResponseValidation(t *testing.T) {
	for _, tc := range []struct {
		cmd, resp string
		valid     bool
	}{
		{":01S8042\r", "401+\r", true}, {":01S8042\r", "401-\r", false},
		{":01S8042\r", "garbage\r", false}, {":01G8000\r", ":01r8042\r", true},
		{":01G8000\r", "\r", false}, {":01G8000\r", ":01r9001\r", false},
	} {
		_, err := validateResponse([]byte(tc.cmd), []byte(tc.resp))
		if (err == nil) != tc.valid {
			t.Errorf("response %q: %v", tc.resp, err)
		}
	}
}

func TestRejectedSetRecoversAndReturnsLiveFeedback(t *testing.T) {
	reject := true
	s := testSession(func(_ string, cmd []byte) ([]byte, error) {
		if cmd[3] == 'G' {
			if cmd[4] == '0' {
				return frame('r', '0', "001"), nil
			}
			return frame('r', '8', "060"), nil
		}
		if reject {
			return nil, errors.New("not ready")
		}
		return []byte("401+\r"), nil
	})
	if _, err := s.command(frame('S', '8', "042")); err != nil {
		t.Fatal(err)
	}
	resp, err := s.command(frame('G', '8', "000"))
	if err != nil || string(resp) != ":01r8042\r" {
		t.Fatalf("pending feedback: %q, %v", resp, err)
	}
	reject = false
	s.advance(time.Now())
	resp, err = s.command(frame('G', '8', "000"))
	if err != nil || string(resp) != ":01r8060\r" {
		t.Fatalf("live feedback: %q, %v", resp, err)
	}
}

func TestPublicActionsAndDeviceIsolation(t *testing.T) {
	for _, addr := range []string{"test-a", "test-b"} {
		s := testSession(func(_ string, cmd []byte) ([]byte, error) {
			if cmd[3] == 'G' {
				return frame('r', '0', "000"), nil
			}
			return []byte("401+\r"), nil
		})
		s.starting = true
		sessions.Store(addr, s)
		defer sessions.Delete(addr)
	}
	ctx := context.Background()
	if err := SetInput(ctx, "test-a", "hdmi2"); err != nil {
		t.Fatal(err)
	}
	if err := SetVolume(ctx, "test-a", 42); err != nil {
		t.Fatal(err)
	}
	if err := SetMute(ctx, "test-a", true); err != nil {
		t.Fatal(err)
	}
	input, _ := GetInput("test-a")
	volume, _ := GetVolume("test-a")
	mute, _ := GetMute("test-a")
	other, _ := GetInput("test-b")
	if input.Input != "hdmi2" || volume.Volume != 42 || !mute.Muted || other.Input != "hdmi1" {
		t.Fatal("incorrect synthetic state or cross-device leakage")
	}
	if SetInput(ctx, "test-a", "invalid") == nil || SetVolume(ctx, "test-a", -1) == nil || SetVolume(ctx, "test-a", 101) == nil {
		t.Fatal("invalid values accepted")
	}
	s := sessionFor("test-a")
	s.starting = false
	power, err := GetPower(ctx, "test-a")
	if err != nil || power.Power != "on" {
		t.Fatalf("blanked power: %+v, %v", power, err)
	}
}

func TestConcurrentCommands(t *testing.T) {
	addr := "test-concurrent"
	s := testSession(func(_ string, _ []byte) ([]byte, error) { return []byte("401+\r"), nil })
	s.starting = true
	sessions.Store(addr, s)
	defer sessions.Delete(addr)
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(v int) {
			defer wg.Done()
			if err := SetVolume(context.Background(), addr, v); err != nil {
				t.Error(err)
			}
			if _, err := GetVolume(addr); err != nil {
				t.Error(err)
			}
		}(i)
	}
	wg.Wait()
	if len(s.pending) != 1 {
		t.Fatal("volume requests did not coalesce")
	}
}

func TestBackgroundReplay(t *testing.T) {
	addr := "test-background"
	s := testSession(func(_ string, cmd []byte) ([]byte, error) {
		if cmd[3] == 'G' {
			return frame('r', '0', "001"), nil
		}
		return []byte("401+\r"), nil
	})
	s.worker = false
	sessions.Store(addr, s)
	defer sessions.Delete(addr)
	SetPower(context.Background(), addr, true)
	SetInput(context.Background(), addr, "hdmi2")
	limit := time.Now().Add(3 * probeInterval)
	for time.Now().Before(limit) {
		s.mu.Lock()
		done := !s.worker && len(s.pending) == 0 && !s.starting
		s.mu.Unlock()
		if done {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("background work did not finish without status polling")
}
