package daggerfixture

import (
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"slices"
)

const (
	PathRoot = "dag+check://lint"
	PathA    = PathRoot + "?go-package=a"
	PathB    = PathRoot + "?go-package=b"
)

// CollectionOptions lists parents and leaves as full-path metadata selectors.
// Offered names the narrow options; none of the roots belongs in a question.
func CollectionOptions() (config Config, offered []string) {
	config.Leaves = append(slices.Clone(Leaves), PathA, PathB)
	config.Links = append(slices.Clone(config.Leaves),
		fixturekit.SmartTestRoot, fixturekit.SmartTestRoot+"?go-module=.",
		fixturekit.SmartPackageA, fixturekit.SmartPackageB, PathRoot)
	offered = append(slices.Clone(config.Leaves), fixturekit.SmartPackageA, fixturekit.SmartPackageB)
	slices.Sort(offered)
	return config, offered
}
