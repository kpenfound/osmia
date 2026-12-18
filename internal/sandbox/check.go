package sandbox

import (
	"context"
	"errors"
	"fmt"

	"github.com/kpenfound/agentcore/agent"
)

// Check reports whether the template saved now exists and carries Git and a Claude
// Code of ClaudeMinVersion or later, the first release that runs Fable 5.2. It
// asks the saved template itself: it creates a short-lived sandbox from it,
// reads the versions there and removes that sandbox. It keeps no
// evidence, so a template replaced by a build on either path, a removed
// template or a failed build attempt is judged on what is saved at the time.
func (h Host) Check(ctx context.Context) error {
	return h.withTemplate(ctx, h.checkVersions)
}

// CheckGit verifies that Git runs in the saved session template.
func (h Host) CheckGit(ctx context.Context) error {
	return h.withTemplate(ctx, h.checkGit)
}

func (h Host) withTemplate(ctx context.Context, check func(context.Context, string) error) error {
	if _, err := h.resolve("sbx"); err != nil {
		return err
	}
	name := uniqueName("osmia-check-")
	_, createErr := h.sbx(ctx, "", "create", "--no-progress", "--name", name, "--skills", "off", "--template", Template, "claude")
	defer func() {
		rmErr := h.removeTemporary(ctx, name)
		if rmErr != nil && createErr == nil {
			h.say("warning: %v", rmErr)
		}
	}()
	if errors.Is(createErr, agent.ErrRegistryRateLimited) {
		return createErr
	}
	if createErr != nil {
		return fmt.Errorf("template %s is not usable; it must be saved with osmia sandbox build: %w", Template, createErr)
	}
	return check(ctx, name)
}

func (h Host) checkVersions(ctx context.Context, name string) error {
	out, err := h.sbx(ctx, "", "exec", name, "claude", "--version")
	if err != nil {
		return fmt.Errorf("could not read Claude Code's version in template %s: %w", Template, err)
	}
	version := firstVersion(out)
	if version == "" {
		return fmt.Errorf("could not read Claude Code's version in template %s from: claude --version", Template)
	}
	if !atLeast(version, ClaudeMinVersion) {
		return fmt.Errorf("template %s has Claude Code %s, older than %s, the first release that runs Fable 5.2; rebuild it with osmia sandbox build", Template, version, ClaudeMinVersion)
	}
	if err := h.checkGit(ctx, name); err != nil {
		return err
	}
	h.say("Template %s has Claude Code %s, which runs Fable 5.2 (%s or later).", Template, version, ClaudeMinVersion)
	return nil
}

func (h Host) checkGit(ctx context.Context, name string) error {
	if _, err := h.sbx(ctx, "", "exec", name, "git", "--version"); err != nil {
		return fmt.Errorf("template %s has no usable Git: %w", Template, err)
	}
	return nil
}
