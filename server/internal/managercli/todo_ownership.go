package managercli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/db"
)

// todoOwnershipCommand is `assistant todo-ownership [--summary]`: which of the built-in manager's to-dos the storage
// split (#34278) keeps as tasks, moves to the personal to-dos or is blocked by, and why. It only reads: the connection
// and the transaction are both read-only. It prints counts, reasons and ids, never a title or notes.
func todoOwnershipCommand(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	flags := flag.NewFlagSet("assistant todo-ownership", flag.ContinueOnError)
	flags.SetOutput(stderr)
	summary := flags.Bool("summary", false, "print only the counts, without the to-do ids")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("assistant todo-ownership takes no arguments")
	}
	url, err := builtinDatabaseURL()
	if err != nil {
		return err
	}
	d, err := db.AttachReadOnly(ctx, url, db.ManagerSet)
	if err != nil {
		return fmt.Errorf("the built-in manager's database %s: %w", db.DatabaseName(url), err)
	}
	defer d.Close()
	rows, err := db.ReadTodoOwnership(ctx, d)
	if err != nil {
		return fmt.Errorf("the built-in manager's database %s: %w", db.DatabaseName(url), err)
	}
	_, err = io.WriteString(stdout, todoOwnershipReport(rows, *summary))
	return err
}

// todoOwnershipReport is the command's output: the totals, a count per group of rows judged alike, and, unless summary,
// a tab-separated line per to-do. rows come grouped (db.ReadTodoOwnership).
func todoOwnershipReport(rows []db.TodoOwnership, summary bool) string {
	owners := map[string]int{}
	marked, extended := 0, 0
	groups := map[string]int{}
	var order []string
	var items strings.Builder
	for _, r := range rows {
		owners[r.Owner]++
		if r.Owner == db.TodoOwnerTask && r.ItemType == db.ItemTypePersonal {
			marked++
		}
		if r.Category == db.TodoEvidenceExtended {
			extended++
		}
		itemType := r.ItemType
		if itemType == "" {
			itemType = "unset"
		}
		group := strings.Join([]string{r.Owner, r.Category, r.Reason, itemType}, "\t")
		if groups[group]++; groups[group] == 1 {
			order = append(order, group)
		}
		fmt.Fprintf(&items, "%s\t%s\t%s\n", group, r.TodoID, strings.Join(r.Evidence, ","))
	}
	slices.Sort(order)
	var out strings.Builder
	fmt.Fprintf(&out, "to-dos %d: task %d, personal %d, blocked %d\n", len(rows),
		owners[db.TodoOwnerTask], owners[db.TodoOwnerPersonal], owners[db.TodoOwnerBlocked])
	fmt.Fprintf(&out, "marked personal but kept as a task: %d\n", marked)
	fmt.Fprintf(&out, "a task by extended evidence only: %d\n", extended)
	out.WriteString("\nowner\tcategory\treason\titem_type\tcount\n")
	for _, group := range order {
		fmt.Fprintf(&out, "%s\t%d\n", group, groups[group])
	}
	if !summary {
		out.WriteString("\nowner\tcategory\treason\titem_type\ttodo_id\tevidence\n" + items.String())
	}
	return out.String()
}
