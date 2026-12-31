package session

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/niljub/vastly/internal/envfile"
	"github.com/niljub/vastly/internal/vast"
)

var verifyGoneWait = 15 * time.Second

func (st *State) endpoint() envfile.Endpoint {
	return envfile.Endpoint{BaseURL: st.BaseURL, APIKey: st.APIKey, Model: st.Model}
}

// The foreground session owns the endpoint. A stale .env or a saved lease
// surviving a crash is not a running local tunnel.
func CurrentEndpoint() (envfile.Endpoint, error) {
	var empty envfile.Endpoint
	_, active, err := activeUp()
	if err != nil {
		return empty, err
	}
	if !active {
		return empty, errors.New("no active session; run vastly up first")
	}
	st, err := Load()
	if err != nil {
		return empty, err
	}
	if st == nil || !st.Ready || st.Owner == "" || st.Deleting || st.InstanceID <= 0 || st.EnvPath == "" || st.Model == "" || st.APIKey == "" || stopRequested(st.Owner) || st.LocalPort <= 0 || st.LocalPort > 65535 || st.BaseURL != fmt.Sprintf("http://127.0.0.1:%d/v1", st.LocalPort) {
		return empty, errors.New("local endpoint is not ready; check vastly status")
	}
	return st.endpoint(), nil
}

// Resolve an uncertain create only by its unique, unpredictable label.
// If we know both identifiers, neither alone authorizes a side effect.
func (t target) match(list []vast.Instance) (*vast.Instance, error) {
	var found *vast.Instance
	for i := range list {
		row := &list[i]
		if row.ID == t.ID && row.Label != t.Label {
			return nil, fmt.Errorf("instance %d no longer matches label %q", t.ID, t.Label)
		}
		if row.Label != t.Label {
			continue
		}
		if found != nil {
			return nil, fmt.Errorf("label %q is ambiguous: instances %d and %d", t.Label, found.ID, row.ID)
		}
		found = row
	}
	if found != nil && t.ID != 0 && found.ID != t.ID {
		return nil, fmt.Errorf("expected %d but label %q belongs to %d", t.ID, t.Label, found.ID)
	}
	return found, nil
}

func (rt *Runtime) verifyGone(id int64) error {
	ctx, cancel := context.WithTimeout(context.Background(), transientGrace+verifyGoneWait)
	defer cancel()
	return rt.verifyAbsent(ctx, rt.Vast.WithContext(ctx), target{ID: id})
}

// A successful DELETE only acknowledges a request. Two consecutive complete
// inventories without the ID and the label must corroborate it.
func (rt *Runtime) verifyAbsent(ctx context.Context, c *vast.Client, t target) error {
	absent := 0
	var present time.Time // since when it has been listed without an outage
	failing := outage{out: rt.err()}
	for {
		list, err := c.ListInstances()
		if err != nil {
			absent, present = 0, time.Time{}
			if err := failing.pause(ctx, err); err != nil {
				return err
			}
			continue
		}
		failing.over()
		missing := true
		for _, row := range list {
			if t.Label != "" && row.Label == t.Label && row.ID != t.ID {
				return fmt.Errorf("label %q now also matches %d", t.Label, row.ID)
			}
			if row.ID != t.ID {
				continue
			}
			if t.Label != "" && row.Label != t.Label {
				return fmt.Errorf("label changed for %d", t.ID)
			}
			missing = false
		}
		if missing {
			if absent++; absent == 2 {
				return nil
			}
		} else {
			absent = 0
			if present.IsZero() {
				present = time.Now()
			}
			if time.Since(present) >= verifyGoneWait {
				return fmt.Errorf("instance %d is still listed after deletion", t.ID)
			}
		}
		if err := wait(ctx, retryStep()); err != nil {
			return fmt.Errorf("could not verify deletion of %d: %w", t.ID, err)
		}
	}
}

// initialInventory guards commands that protect no rental, so it fails quickly.
func initialInventory(ctx context.Context, c *vast.Client) ([]vast.Instance, error) {
	for attempt := 0; ; attempt++ {
		list, err := c.ListInstances()
		var apiErr *vast.HTTPError
		if attempt == 2 || !errors.As(err, &apiErr) || apiErr.Status < 500 {
			return list, err
		}
		if err := wait(ctx, time.Duration(attempt+1)*100*time.Millisecond); err != nil {
			return nil, err
		}
	}
}

// Cleanup has its own bounded budget, including inventory, DELETE and
// verification, even when startup was cancelled. Persist before every DELETE.
func (rt *Runtime) remove(t target, retry bool, secret string, persist func(target) error) error {
	ctx, cancel := context.WithTimeout(context.Background(), transientGrace+verifyGoneWait)
	defer cancel()
	c := rt.Vast.WithContext(ctx, secret)
	var list []vast.Instance
	if err := rt.retry(ctx, func() (err error) { list, err = c.ListInstances(); return err }); err != nil {
		return err
	}
	row, err := t.match(list)
	if err != nil {
		return err
	}
	if row == nil {
		if !retry || t.ID == 0 {
			return fmt.Errorf("recorded lease %q (id %d) is not visible", t.Label, t.ID)
		}
		// A 404 can be an authentication failure, so it is not evidence.
		err := rt.retry(ctx, func() error { _, err := c.GetInstance(t.ID); return err })
		if !errors.Is(err, vast.ErrNoInstance) {
			return fmt.Errorf("cannot confirm that %d is gone: %w", t.ID, cmp.Or(err, errors.New("still returned by Vast")))
		}
	} else {
		t.ID = row.ID
		if err := persist(t); err != nil {
			return err
		}
		if !strings.EqualFold(row.ActualStatus, "destroyed") {
			if err := rt.retry(ctx, func() error { return c.DestroyInstance(t.ID) }); err != nil && !vast.IsGone(err) {
				return err
			}
		}
	}
	return rt.verifyAbsent(ctx, c, t)
}

// Absence proves nothing until Vast has shown the instance once to this same
// account. A create reply alone can be contradictory, or ahead of the inventory.
func (rt *Runtime) recoverable(st *State) bool {
	return st.InstanceID != 0 && st.Account == rt.account() && (st.Seen || st.Ready || st.Deleting)
}

func (rt *Runtime) destroyRecorded(st *State) error {
	err := rt.remove(target{ID: st.InstanceID, Label: st.Label}, rt.recoverable(st), st.APIKey, func(t target) error {
		st.InstanceID = t.ID
		st.Deleting = true
		st.Ready = false
		return Save(st)
	})
	if err != nil {
		fmt.Fprintf(rt.err(), "cleanup unverified for %s (id %d); charges may continue. Retry vastly down and check the Vast console.\n", st.Label, st.InstanceID)
		return err
	}
	if st.EnvPath != "" {
		if err := envfile.RemoveOwned(st.EnvPath, st.endpoint()); err != nil {
			return fmt.Errorf("instance destroyed; removing owned endpoint: %w", err)
		}
	}
	if err := Clear(); err != nil {
		return err
	}
	fmt.Fprintf(rt.out(), "destroyed %d\n", st.InstanceID)
	return nil
}

func (rt *Runtime) Down(all bool) error { return rt.DownID(all, 0) }

func (rt *Runtime) DownID(all bool, wantID int64) error {
	if wantID < 0 || (all && wantID != 0) {
		return errors.New("choose an instance ID or --all")
	}
	done, err := acquire("down", "down")
	if err != nil {
		return err
	}
	defer done()
	unlock, err := acquire("session", "down")
	if errors.Is(err, errBusy) {
		if all {
			return errors.New("stop the active session with vastly down before --all")
		}
		return rt.stopOwner(wantID)
	}
	if err != nil {
		return err
	}
	defer unlock()
	st, err := rt.recorded()
	if err != nil {
		return err
	}
	if !all && st != nil && (wantID == 0 || wantID == st.InstanceID) {
		return rt.destroyRecorded(st)
	}
	return rt.downTargets(all, wantID, st)
}

// Only ask the matching foreground owner to stop, through its stop file. A PID
// can be recycled, so it is never signalled. A concurrent down must never race the owner's cleanup.
func (rt *Runtime) stopOwner(wantID int64) error {
	st, err := rt.recorded()
	if err != nil {
		return err
	}
	if st == nil || st.Owner == "" || (wantID != 0 && wantID != st.InstanceID) {
		return errors.New("no matching foreground lease; check vastly status")
	}
	ctx, cancel := context.WithTimeout(context.Background(), transientGrace+verifyGoneWait+5*time.Second)
	defer cancel()
	c := rt.Vast.WithContext(ctx, st.APIKey)
	t := target{ID: st.InstanceID, Label: st.Label}
	list, err := c.ListInstances()
	switch {
	case err == nil:
		row, err := t.match(list)
		if err != nil {
			return err
		}
		if row == nil {
			return errors.New("foreground lease is not visible; interrupt the owning process and check the Vast console")
		}
		t.ID = row.ID
	case !transient(err):
		return err
	default: // The owner checks the identity itself before it deletes anything.
	}
	if err := requestStop(st.Owner); err != nil {
		return err
	}
	for {
		unlock, err := acquire("session", "down")
		if err == nil {
			defer unlock()
			if remaining, err := rt.recorded(); err != nil || remaining != nil {
				return errors.New("session ended with unresolved cleanup; retry vastly down")
			}
			if err := rt.verifyAbsent(ctx, c, t); err != nil {
				return err
			}
			fmt.Fprintf(rt.out(), "stopped session; instance %d destroyed\n", t.ID)
			return nil
		}
		if !errors.Is(err, errBusy) {
			return err
		}
		if err := wait(ctx, 100*time.Millisecond); err != nil {
			return fmt.Errorf("session stop unconfirmed; check the Vast console: %w", err)
		}
	}
}

func (rt *Runtime) downTargets(all bool, wantID int64, st *State) error {
	j, err := rt.readCleanup()
	if err != nil {
		return err
	}
	list, err := rt.Vast.ListInstances()
	if err != nil {
		return err
	}
	targets := map[int64]string{}
	for id, label := range j.Pending {
		if all || id == wantID {
			targets[id] = label
		}
	}
	for _, row := range list {
		if !vast.IsVastlyLabel(row.Label) || (wantID != 0 && row.ID != wantID) {
			continue
		}
		if label, ok := targets[row.ID]; ok && label != row.Label {
			return fmt.Errorf("pending cleanup label changed for %d", row.ID)
		}
		targets[row.ID] = row.Label
	}
	var recordedID int64
	if st != nil && all {
		row, err := (target{ID: st.InstanceID, Label: st.Label}).match(list)
		if err != nil {
			return err
		}
		switch {
		case row != nil:
			recordedID = row.ID
		case rt.recoverable(st):
			// destroyRecorded still requires an empty detail reply and repeated absence.
			recordedID = st.InstanceID
			targets[recordedID] = st.Label
		default:
			return errors.New("recorded lease invisible; reconcile it with vastly down first")
		}
	}
	ids := make([]int64, 0, len(targets))
	for id := range targets {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	if len(ids) == 0 {
		if wantID != 0 {
			return fmt.Errorf("no matching vastly instance %d", wantID)
		}
		if len(j.Pending) > 0 {
			return fmt.Errorf("pending cleanup %v; retry vastly down <id>", j.Pending)
		}
		fmt.Fprintln(rt.out(), "no vastly instances")
		return nil
	}
	if !all && wantID == 0 {
		return fmt.Errorf("no recorded session; select vastly down <id> from %v or use --all", ids)
	}
	if all && rt.ConfirmAll != nil {
		if err := rt.ConfirmAll(ids); err != nil {
			return err
		}
	}
	var failures []error
	for _, id := range ids {
		if id == recordedID {
			if err := rt.destroyRecorded(st); err != nil {
				failures = append(failures, err)
			}
			continue
		}
		label := targets[id]
		if st != nil && st.Label == label {
			return fmt.Errorf("label %s belongs to the recorded lease; use vastly down", label)
		}
		_, retry := j.Pending[id]
		err := rt.remove(target{ID: id, Label: label}, retry, "", func(t target) error { j.Pending[t.ID] = t.Label; return j.save() })
		if err != nil {
			failures = append(failures, fmt.Errorf("cleanup unverified; check the Vast console and retry vastly down %d: %w", id, err))
			continue
		}
		delete(j.Pending, id)
		if err := j.save(); err != nil {
			return errors.Join(append(failures, err)...)
		}
		fmt.Fprintf(rt.out(), "destroyed %d\n", id)
	}
	return errors.Join(failures...)
}
