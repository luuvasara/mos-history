// mos-history keeps the server's readings over time and hands them to its page.
// `start` leaves a sampler running (`daemon`); the other commands ask it.
package main

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const usage = "usage: mos-history start | stop | restart | remove | daemon | list | data BASE64 | save BASE64 | now"

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		// MOS drops stdout when a command fails.
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// argument decodes the JSON the page sends as URL-safe base64: MOS refuses the
// signs of JSON in an argument.
func argument(args []string, into any) error {
	if len(args) != 2 {
		return errors.New(usage)
	}
	if len(args[1]) > 8192 {
		return errors.New("the request is too long")
	}
	raw, err := base64.RawURLEncoding.DecodeString(args[1])
	if err != nil {
		return fmt.Errorf("the request cannot be read: %w", err)
	}
	if err := json.Unmarshal(raw, into); err != nil {
		return fmt.Errorf("the request cannot be read: %w", err)
	}
	return nil
}

func run(args []string, out io.Writer) error {
	if len(args) == 0 {
		return errors.New(usage)
	}
	switch args[0] {
	case "daemon":
		return runDaemon()
	case "start":
		return start()
	case "stop":
		return stop()
	case "restart":
		if err := stop(); err != nil {
			return err
		}
		return start()
	case "remove":
		if err := stop(); err != nil {
			return err
		}
		return os.RemoveAll(runDir)
	case "list":
		return ask(request{Op: "list"}, out)
	case "data":
		var r request
		if err := argument(args, &r); err != nil {
			return err
		}
		r.Op = "data"
		return ask(r, out)
	case "save":
		s := defaults()
		// An interval that is missing or no number is refused, not replaced.
		s.Interval = 0
		if err := argument(args, &s); err != nil {
			return err
		}
		if s.Card == nil {
			s.Card = []string{}
		}
		if err := s.check(); err != nil {
			return err
		}
		// A folder that no pool is mounted under would never be written.
		if s.Folder != "" {
			list, err := mounts()
			if err != nil {
				return err
			}
			if _, err := mountOf(s.Folder, list); err != nil {
				return err
			}
		}
		if err := saveSettings(s); err != nil {
			return err
		}
		return ask(request{Op: "list"}, out)
	case "now":
		return ask(request{Op: "save"}, out)
	}
	return errors.New(usage)
}

// running is the sampler's process id, or 0. The lock tells: the file alone may
// be left from a process that died.
func running() (int, error) {
	f, err := lockRun()
	if err == nil {
		f.Close()
		return 0, nil
	}
	if !errors.Is(err, errRunning) {
		return 0, err
	}
	b, err := os.ReadFile(pidFile())
	if err != nil {
		return 0, err
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || pid <= 1 {
		return 0, fmt.Errorf("the sampler runs but %s names no process", pidFile())
	}
	return pid, nil
}

func start() error {
	if pid, err := running(); err != nil || pid != 0 {
		return err
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	log, err := os.OpenFile(logFile(), os.O_WRONLY|os.O_CREATE|os.O_TRUNC|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer log.Close()
	cmd := exec.Command(self, "daemon")
	// Its own session and no pipe to the caller: MOS's start script must not wait for it.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Stdout, cmd.Stderr = log, log
	cmd.Dir = "/"
	if err := cmd.Start(); err != nil {
		return err
	}
	// Back only when the sampler answers: a stop right after a start must find it.
	ended := make(chan error, 1)
	go func() { ended <- cmd.Wait() }()
	for range 200 {
		if answers() {
			return nil
		}
		select {
		case <-ended:
			// Another start may have won.
			if answers() {
				return nil
			}
			said, err := os.ReadFile(logFile())
			if err != nil {
				return fmt.Errorf("the sampler ended at once: %w", err)
			}
			return fmt.Errorf("the sampler ended at once: %s", strings.TrimSpace(string(said)))
		case <-time.After(50 * time.Millisecond):
		}
	}
	return errors.New("the sampler did not answer within 10 seconds")
}

func answers() bool {
	c, err := net.DialTimeout("unix", socketFile(), time.Second)
	if err != nil {
		return false
	}
	c.Close()
	return true
}

func stop() error {
	pid, err := running()
	if err != nil || pid == 0 {
		return err
	}
	if err := syscall.Kill(pid, syscall.SIGTERM); err != nil {
		return err
	}
	for range 600 {
		if p, err := running(); err != nil || p == 0 {
			return err
		}
		time.Sleep(100 * time.Millisecond)
	}
	return errors.New("the sampler did not stop within a minute")
}
