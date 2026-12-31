package session

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/niljub/vastly/internal/envfile"
	"github.com/niljub/vastly/internal/vast"
)

// Forget drops the lease record without destroying anything. It is only for a
// person who has checked the Vast console. Nothing calls it automatically.
func (rt *Runtime) Forget() error {
	for _, name := range []string{"down", "session"} {
		unlock, err := acquire(name, "down")
		if err != nil {
			return fmt.Errorf("cannot forget a lease while vastly is running: %w", err)
		}
		defer unlock()
	}
	// Not recorded(): a replaced API key is one reason to need this.
	st, err := Load()
	if err != nil {
		return err
	}
	if st == nil {
		return errors.New("no recorded lease to forget")
	}
	list, err := initialInventory(context.Background(), rt.Vast)
	if err != nil {
		return fmt.Errorf("cannot check whether the instance still exists, nothing was forgotten: %w", err)
	}
	fmt.Fprintf(rt.out(), "recorded lease: %s (id %d), model %s, quoted $%g/hr\ncurrent instances:\n", st.Label, st.InstanceID, st.Model, st.Quote)
	if len(list) == 0 {
		fmt.Fprintln(rt.out(), "none")
	} else {
		printInstances(rt.out(), list, st, nil)
	}
	for _, row := range list {
		if row.ID == st.InstanceID || row.Label == st.Label {
			return fmt.Errorf("instance %d still exists; destroy it with vastly down or in the Vast console, nothing was forgotten", row.ID)
		}
	}
	if st.InstanceID != 0 {
		if _, err := rt.Vast.GetInstance(st.InstanceID); err == nil {
			return fmt.Errorf("instance %d still exists; nothing was forgotten", st.InstanceID)
		} else if !errors.Is(err, vast.ErrNoInstance) {
			return fmt.Errorf("cannot check instance %d, nothing was forgotten: %w", st.InstanceID, err)
		}
	}
	if st.Account != rt.account() {
		fmt.Fprintln(rt.out(), "WARNING: this lease was created with a different API key. If that key belongs to another account, the instance is not shown above.")
	}
	want := "forget " + st.Label
	fmt.Fprintf(rt.out(), "WARNING: forgetting does not destroy a rental. If it still exists, billing continues and vastly no longer tracks it.\nCheck the Vast console first. Type %q to continue: ", want)
	line, _ := bufio.NewReader(rt.in()).ReadString('\n')
	if strings.TrimSpace(line) != want {
		return errors.New("cancelled, nothing was forgotten")
	}
	if st.EnvPath != "" {
		if err := envfile.RemoveOwned(st.EnvPath, st.endpoint()); err != nil {
			fmt.Fprintf(rt.err(), "warning: endpoint settings left in %s: %v\n", st.EnvPath, err)
		}
	}
	if err := Clear(); err != nil {
		return err
	}
	fmt.Fprintf(rt.out(), "forgot %s; no instance was destroyed\n", st.Label)
	return nil
}
