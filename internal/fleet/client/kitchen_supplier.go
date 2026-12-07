package client

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"

	"github.com/kpenfound/osmia/internal/kitchen/skills"
)

type kitchenSupplierConfig struct {
	Intent       skills.Intent
	Executable   string
	Arguments    []string
	ApprovalFile string
}

func readKitchenJSON(path string, value any) error {
	f, err := os.Open(path)
	if err != nil {
		return errors.New("cannot open local kitchen supplier configuration or approval")
	}
	defer f.Close()
	d := json.NewDecoder(io.LimitReader(f, 1<<20))
	d.DisallowUnknownFields()
	if err := d.Decode(value); err != nil {
		return errors.New("invalid local kitchen supplier configuration or approval")
	}
	var extra any
	if d.Decode(&extra) != io.EOF {
		return errors.New("expected one kitchen configuration or approval record")
	}
	return nil
}

func kitchenSupplier(path string) (kitchenSupplierConfig, skills.Adapter, skills.ApprovalVerifier, error) {
	var cfg kitchenSupplierConfig
	if path == "" {
		return cfg, nil, nil, nil
	}
	if err := readKitchenJSON(path, &cfg); err != nil {
		return cfg, nil, nil, err
	}
	if !filepath.IsAbs(cfg.Executable) || !filepath.IsAbs(cfg.ApprovalFile) {
		return cfg, nil, nil, errors.New("supplier executable and independent owner approval file must be absolute paths")
	}
	return cfg, skills.ProcessAdapter{Executable: cfg.Executable, Arguments: cfg.Arguments}, kitchenApprovalFile(cfg.ApprovalFile), nil
}

type kitchenApprovalFile string

func (p kitchenApprovalFile) Verify(_ context.Context, identity skills.Identity) (skills.Approval, error) {
	var approval skills.Approval
	if err := readKitchenJSON(string(p), &approval); err != nil {
		return approval, err
	}
	if approval.Identity != identity {
		return skills.Approval{}, errors.New("local owner decision does not authorize the intended artifact")
	}
	return approval, nil
}
