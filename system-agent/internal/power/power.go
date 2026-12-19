// Package power runs the two fixed power actions after a fresh password check.
package power

import (
	"context"
	"errors"
	"log"
	"os/exec"
	"sync"
	"time"
)

var Commands = map[string]string{"reboot": "/sbin/reboot", "poweroff": "/sbin/poweroff"}

type Controller struct {
	mu      sync.Mutex
	pending bool
	Run     func(context.Context, string) error
	// Busy reports work that must not be interrupted (a Compose deploy, for example).
	Busy func() string
}

func New() *Controller { return &Controller{Run: run} }

func run(ctx context.Context, action string) error {
	path, ok := Commands[action]
	if !ok {
		return errors.New("invalid power action")
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, path)
	cmd.Env = []string{"PATH=/sbin:/usr/sbin:/bin:/usr/bin", "LANG=C"}
	return cmd.Run()
}

// Pending reports a requested power action (so nothing new starts).
func (c *Controller) Pending() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.pending {
		return "The server is shutting down or restarting."
	}
	return ""
}

var ErrPending = errors.New("A power action is already in progress.")

// Do starts action once. The caller has already verified the password.
func (c *Controller) Do(ctx context.Context, action string) error {
	if _, ok := Commands[action]; !ok {
		return errors.New("invalid power action")
	}
	if c.Busy != nil {
		if why := c.Busy(); why != "" {
			return errors.New(why)
		}
	}
	c.mu.Lock()
	if c.pending {
		c.mu.Unlock()
		return ErrPending
	}
	c.pending = true
	c.mu.Unlock()
	if err := c.Run(ctx, action); err != nil {
		log.Printf("Power action failed: %s", action)
		c.mu.Lock()
		c.pending = false
		c.mu.Unlock()
		return errors.New("The power command failed.")
	}
	log.Printf("Power action requested: %s", action)
	return nil
}
