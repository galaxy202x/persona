// Package usageledger owns the node's token-usage ledger state machine: the
// per-minute/per-model bucket aggregation and fork deduplication (Meter), the
// background project-directory resolver book (DirBook), the historical
// backfill and week planning, and the database-backed opencode query.
//
// It is an effectful application package: it reads transcript files and runs
// the resolver goroutine and rate-limited scans. Every host effect is injected
// through narrow ports (file opener, zstd reader, directory resolver, clock);
// the package never imports internal/node or any package that reaches it, so
// the execution-domain import guard stays green. The node root binds the host
// ports to usagezst and keeps only the *Node RPC and lifecycle wiring.
//
// Wire request shapes are strongly typed (Request/Status); no
// map[string]any crosses this package's boundary.
//
//persona:layer application
package usageledger
