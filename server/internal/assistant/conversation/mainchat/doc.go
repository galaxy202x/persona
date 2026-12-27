// Package mainchat owns the main conversation: which one it is, how that selection changes, what a replaced one leaves
// for the next, and the last confirmed place it ran. Selection holds the rules; Chat holds the lock, the handoff and the
// observation, and runs the start, clear and idle-rotation flows. The settings keep storing the selection, under the
// same fields: the root converts it in one place and this package decides every change to it.
//
//persona:layer application
package mainchat
