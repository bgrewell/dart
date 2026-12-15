package main

import (
	"github.com/bgrewell/dart/internal/engine"
	"github.com/bgrewell/dart/internal/engine/actions"
	"github.com/bgrewell/dart/internal/engine/assertions"
)

// newRegistry returns the built-in action and assertion types. dart
// validate uses it as its type catalog, with no nodes.
func newRegistry(opts actions.Options) (*engine.Registry, error) {
	reg := engine.NewRegistry()
	if err := actions.Register(reg, opts); err != nil {
		return nil, err
	}
	if err := assertions.Register(reg); err != nil {
		return nil, err
	}
	return reg, nil
}
