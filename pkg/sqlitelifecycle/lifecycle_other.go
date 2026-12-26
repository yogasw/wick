//go:build !linux || android

package sqlitelifecycle

import (
	"context"
	"fmt"
)

type Lease struct{}

func unsupported() error                                                    { return fmt.Errorf("SQLite lifecycle unsupported on this platform") }
func Provision(path string) error                                           { return unsupported() }
func (*Lease) Close() error                                                 { return nil }
func (*Lease) Path() string                                                 { return "" }
func (*Lease) Recheck(context.Context) error                                { return unsupported() }
func AcquireCoreIfProvisioned(context.Context, string) (*Lease, error)      { return nil, nil }
func AcquireMigrationIfProvisioned(context.Context, string) (*Lease, error) { return nil, nil }
func AcquireSnapshot(context.Context, string) (*Lease, error)               { return nil, unsupported() }
func AcquireReplacement(context.Context, string) (*Lease, error)            { return nil, unsupported() }
