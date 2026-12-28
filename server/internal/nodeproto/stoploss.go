package nodeproto

// StopLossSync is the optional bidirectional stop-loss synchronization capability.
// Nodes announce it in Announced (never Required) and Managers advertise it in NodeInfoQuery.ManagerFeatures
// so N/N-1 peers interoperate without deadlocking reconnect sync barriers.
const StopLossSync = "stoploss_sync_v1"

// StopLossFallbackSeq is the optional additive capability indicating that a node's stop-loss Fence honors
// StopLossSnapshot.FallbackSeq so same-revision merged fallback corrections and authoritative heals supersede
// earlier partial fallbacks without weakening stale-snapshot rejection. Older stoploss_sync_v1-only nodes omit
// it and receive only authoritative snapshots (FallbackSeq == 0).
const StopLossFallbackSeq = "stoploss_fallback_seq_v1"

// MethodStopLossSync pushes an authoritative monotonic stop-loss snapshot to a node over ControlLane.
const MethodStopLossSync = "control.stoploss.sync"

// EventStopLossSync delivers asynchronous stop-loss snapshot updates to a node over ControlLane.
const EventStopLossSync = "control.stoploss.event"
