package session

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"text/tabwriter"
	"unicode"

	"github.com/niljub/vastly/internal/vast"
)

func isDestroyed(row vast.Instance) bool { return strings.EqualFold(row.ActualStatus, "destroyed") }

// List shows every instance on the account that Vast has not destroyed,
// including stopped ones, because they can still incur storage charges.
// It never changes anything. Damaged local records are reported after the rows.
func (rt *Runtime) List() error {
	list, err := initialInventory(context.Background(), rt.Vast)
	if err != nil {
		return fmt.Errorf("cannot list instances: %w", err)
	}
	list = slices.DeleteFunc(list, isDestroyed)
	st, leaseErr := rt.recorded()
	pending, journalErr := rt.readCleanup()
	if len(list) == 0 {
		fmt.Fprintln(rt.out(), "no active instances")
	} else {
		printInstances(rt.out(), list, st, pending)
	}
	if st != nil {
		row, err := (target{ID: st.InstanceID, Label: st.Label}).match(list)
		switch {
		case err != nil:
			fmt.Fprintf(rt.err(), "warning: recorded lease conflicts with the inventory: %v\n", err)
		case row == nil:
			fmt.Fprintf(rt.err(), "warning: recorded lease %s (id %d) is not listed; check the Vast console\n", st.Label, st.InstanceID)
		}
	}
	return errors.Join(leaseErr, journalErr)
}

func printInstances(w io.Writer, list []vast.Instance, st *State, pending *cleanupJournal) {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "ID\tSTATUS\t$/HR\tMANAGED\tLABEL")
	for _, row := range list {
		managed := "no"
		if vast.IsVastlyLabel(row.Label) {
			managed = "yes"
			if st != nil && st.Label == row.Label && (st.InstanceID == 0 || st.InstanceID == row.ID) {
				managed = "yes (recorded lease)"
			} else if pending != nil && pending.Pending[row.ID] == row.Label {
				managed = "yes (cleanup pending)"
			}
		}
		rate := "unknown"
		if validRate(row.DPHTotal) {
			rate = fmt.Sprintf("%.4g", row.DPHTotal)
		}
		_, _ = fmt.Fprintf(tw, "%d\t%s\t%s\t%s\t%s\n", row.ID, printable(row.ActualStatus), rate, managed, printable(row.Label))
	}
	_ = tw.Flush()
}

// Labels of unmanaged instances are arbitrary text.
func printable(s string) string {
	return strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return '?'
		}
		return r
	}, s)
}

// refuseExisting stops before a rental while any managed instance or unresolved
// record exists. Only an explicit replacement ID exempts the recorded lease.
// It shows what it found and leaves the decision to the user. An inventory that
// cannot be read completely also stops the rental.
func (rt *Runtime) refuseExisting(ctx context.Context, st *State, pending *cleanupJournal, replaceID int64) error {
	var found []error
	if st != nil && (replaceID == 0 || replaceID != st.InstanceID) {
		found = append(found, fmt.Errorf("recorded lease %s (id %d) is unresolved", st.Label, st.InstanceID))
	}
	if len(pending.Pending) > 0 {
		found = append(found, fmt.Errorf("unresolved cleanup for %v", pending.Pending))
	}
	list, err := initialInventory(ctx, rt.Vast.WithContext(ctx))
	if err != nil {
		return errors.Join(append(found, fmt.Errorf("cannot check for existing instances, nothing was rented: %w", err))...)
	}
	list = slices.DeleteFunc(list, func(row vast.Instance) bool {
		replaced := replaceID != 0 && row.ID == replaceID && st != nil && row.Label == st.Label
		return replaced || isDestroyed(row) || !vast.IsVastlyLabel(row.Label)
	})
	if len(list) > 0 {
		printInstances(rt.out(), list, st, pending)
		found = append(found, fmt.Errorf("%d managed instance(s) already exist", len(list)))
	}
	if len(found) == 0 {
		return nil
	}
	return errors.Join(append(found, errors.New("nothing was rented; run vastly ls, then vastly down or vastly down ID to destroy an instance, or up --replace-id ID to replace the recorded lease"))...)
}
