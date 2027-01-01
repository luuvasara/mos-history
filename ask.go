package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"time"
)

// ask sends one request to the sampler and prints its answer. Right after a
// start the socket is not there yet: a few seconds are given.
func ask(r request, out io.Writer) error {
	var c net.Conn
	var err error
	for range 30 {
		if c, err = net.DialTimeout("unix", socketFile(), time.Second); err == nil {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if err != nil {
		return fmt.Errorf("the sampler is not running (mos-history start starts it): %w", err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(55 * time.Second))
	if err := json.NewEncoder(c).Encode(r); err != nil {
		return err
	}
	var in reply
	if err := json.NewDecoder(c).Decode(&in); err != nil {
		return fmt.Errorf("the sampler gave no answer: %w", err)
	}
	if in.Error != "" {
		return errors.New(in.Error)
	}
	_, err = fmt.Fprintln(out, string(in.Data))
	return err
}
