// Package integration holds end-to-end HTTP and Postgres tests for the Hub's slim user-message
// send path (atomic client_ops, 15s-aged orphan takeover with PG-clock fencing, PoolSend isolation,
// and fail-closed assistant.send_params error handling). It lives in a dedicated testkit package so
// running clientop's unit tests does not pull in the hub root package.
//
//persona:layer testkit
package integration
