// Package archive owns the archived conversations: which ones they are, the lock and the loading of that book, how it is
// stored, and every change to it. Archive holds them and runs archiving, bringing back and what follows, in that order.
// Another flow that archives as part of its own write (a direction's replacement, the main conversation's rotation) takes
// an Edit, which adds the archive's row to that write and takes effect once it is saved. The settings own the commit.
//
//persona:layer application
package archive
