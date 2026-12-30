// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"text/tabwriter"
	"time"

	"github.com/soupyframe/ngcdb/internal/store"
)

const userUsage = `usage: ngcdb user list
       ngcdb user disable HANDLE|ID
       ngcdb user enable HANDLE|ID
       ngcdb user sign-out HANDLE|ID`

// user runs the user subcommands against the database at dsn, writing their
// output to out. Like token, it works when nobody can sign in.
func user(ctx context.Context, dsn string, args []string, out io.Writer) error {
	var run func(st *store.Store) error
	switch {
	case len(args) == 1 && args[0] == "list":
		run = func(st *store.Store) error {
			list, err := st.UserInfos(ctx, "")
			if err != nil {
				return err
			}
			return printUsers(out, list)
		}
	case len(args) == 2 && (args[0] == "disable" || args[0] == "enable" || args[0] == "sign-out"):
		run = func(st *store.Store) error { return changeUser(ctx, st, args[0], args[1], out) }
	default:
		return errors.New(userUsage)
	}
	if err := store.MigrateUp(dsn); err != nil {
		return err
	}
	st, err := store.Open(ctx, dsn)
	if err != nil {
		return err
	}
	defer st.Close()
	return run(st)
}

func changeUser(ctx context.Context, st *store.Store, sub, ref string, out io.Writer) error {
	u, err := st.GetUser(ctx, ref)
	if errors.Is(err, store.ErrNotFound) {
		return fmt.Errorf("nobody with the handle or ID %q has signed in (see ngcdb user list)", ref)
	}
	if err != nil {
		return err
	}
	if sub == "sign-out" {
		n, err := st.RevokeUserSessions(ctx, cliActor, u.ID)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(out, "ended %d sessions of %s\n", n, u.Handle)
		return err
	}
	if _, err := st.SetUserDisabled(ctx, cliActor, u.ID, sub == "disable"); err != nil {
		return err
	}
	if sub == "enable" {
		_, err = fmt.Fprintf(out, "%s may sign in again\n", u.Handle)
		return err
	}
	_, err = fmt.Fprintf(out, "disabled %s and ended their sessions; API tokens they hold still work (ngcdb token list)\n", u.Handle)
	return err
}

func printUsers(out io.Writer, list []store.UserInfo) error {
	when := func(t *time.Time) string {
		if t == nil {
			return "-"
		}
		return t.UTC().Format("2006-01-02 15:04")
	}
	tw := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "HANDLE\tNAME\tSTATUS\tSESSIONS\tLAST SIGN-IN\tID")
	for _, u := range list {
		status := "active"
		if u.Disabled {
			status = "disabled"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%d\t%s\t%s\n", u.Handle, u.DisplayName, status, u.Sessions, when(u.LastSignInAt), u.ID)
	}
	return tw.Flush()
}
