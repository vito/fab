package main

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/vito/fab"
)

// probeLeasedPush exercises the factory's real GitRef.push leased-push path
// against a local bare Git HTTP fixture on an isolated engine. Opens a
// prompt-queued session in this checkout and auto-approves git-push prompts
// strictly for the local /cgi-bin/git/ fixture URL, so the check exercises
// Dagger's real GitRef.push and GitRef.contains without blocking on a human.
func probeLeasedPush(ctx context.Context) error {
	dir, err := os.Getwd()
	if err != nil {
		return err
	}
	held, argv, why, err := fab.HoldSessionQueued(ctx, "probe-leased-push", fab.DefaultSessionCommand, dir, "")
	if err != nil {
		return err
	}
	defer held.Close()
	if why != "" {
		return fmt.Errorf("prompt queue unavailable: %s", why)
	}
	fmt.Printf("held %v in %s at %s\n", argv, dir, held.Client.BaseURL)

	pctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		answered := map[string]bool{}
		for pctx.Err() == nil {
			ps, err := held.Client.Prompts(pctx)
			if err == nil {
				for _, p := range ps {
					// Allow only the fixture's simulated mid-prompt retarget.
					if p.Type == "choice" && !answered[p.ID] {
						choice := "deny"
						if strings.HasPrefix(p.Message, "Allow operator to push dagger/dagger#7 by probe-wait (vito/dagger:fix-inline-module-receiver@") {
							choice = "allow"
						}
						if err := held.Client.AnswerPrompt(pctx, p.ID, fab.PromptAnswer{Choice: &fab.ChoiceAnswer{ID: choice}}); err == nil {
							answered[p.ID] = true
						}
						continue
					}
					if answered[p.ID] || p.Type != "approval" || p.Approval == nil {
						continue
					}
					if !strings.Contains(p.Approval.Subject, "/cgi-bin/git/") {
						continue
					}
					decision := "once"
					if slices.Contains(p.Approval.Decisions, "session") {
						decision = "session"
					}
					if err := held.Client.AnswerPrompt(pctx, p.ID, fab.PromptAnswer{Approval: &decision}); err == nil {
						answered[p.ID] = true
					}
				}
			}
			select {
			case <-pctx.Done():
				return
			case <-time.After(100 * time.Millisecond):
			}
		}
	}()

	// This engine has nothing cached to build these from.
	var built struct {
		Host struct{ Fab, Fixtures struct{ ID string } }
	}
	if err := held.Client.Query(ctx, `{ host { fab: file(path: "/usr/local/bin/fab") { id } fixtures: file(path: "/usr/local/bin/fixtures") { id } } }`, nil, &built); err != nil {
		return fmt.Errorf("host { file }: %w", err)
	}
	var res struct {
		FabDev struct {
			LeasedPushSuite string `json:"leasedPushSuite"`
		} `json:"fabDev"`
	}
	if err := held.Client.Query(ctx, `query($fab: ID!, $fixtures: ID!) { fabDev { leasedPushSuite(binary: $fab, fixtures: $fixtures) } }`,
		map[string]any{"fab": built.Host.Fab.ID, "fixtures": built.Host.Fixtures.ID}, &res); err != nil {
		return fmt.Errorf("fabDev { leasedPushSuite }: %w", err)
	}
	fmt.Println("✔", res.FabDev.LeasedPushSuite)
	return nil
}
