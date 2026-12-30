// admin grants or revokes the admin role, which the API can't, so the first admin is made from inside the deployment.
// It also disables and enables accounts, as the API's admins can, for a deployment whose admins can't sign in.
//
// In the cluster: kubectl -n taiga exec deploy/taiga-backend -- admin -grant you@example.com
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"time"

	"gitea.deepak.science/deepak/taiga/internal/config"
	"gitea.deepak.science/deepak/taiga/internal/models"
)

type action struct {
	grant, revoke, disable, enable string
	list                           bool
}

func main() {
	var a action
	flag.StringVar(&a.grant, "grant", "", "give the account with this email the admin role")
	flag.StringVar(&a.revoke, "revoke", "", "take the admin role from the account with this email")
	flag.StringVar(&a.disable, "disable", "", "disable the account with this email, ending its sessions and keeping its data")
	flag.StringVar(&a.enable, "enable", "", "enable the account with this email again")
	flag.BoolVar(&a.list, "list", false, "list the accounts that hold the role")
	flag.Parse()

	set := 0
	for _, on := range []bool{a.grant != "", a.revoke != "", a.disable != "", a.enable != "", a.list} {
		if on {
			set++
		}
	}
	if set != 1 || flag.NArg() > 0 {
		fmt.Fprintln(os.Stderr, "use exactly one of -grant, -revoke, -disable, -enable or -list")
		flag.Usage()
		os.Exit(2)
	}

	cfg, err := config.Load("config")
	if err != nil {
		log.Fatalf("loading configuration: %v", err)
	}
	m, err := models.New(cfg)
	if err != nil {
		log.Fatalf("opening database: %v", err)
	}
	defer func() { _ = m.Close() }()

	if err := run(context.Background(), m, models.NewAdmins(cfg.Auth.Admins), a, os.Stdout); err != nil {
		_ = m.Close()
		log.Fatal(err)
	}
}

func run(ctx context.Context, m models.Model, admins models.Admins, a action, out io.Writer) error {
	say := func(format string, args ...any) { _, _ = fmt.Fprintf(out, format, args...) }
	switch {
	case a.grant != "":
		u, err := m.SetAdmin(ctx, a.grant, true)
		if err != nil {
			return describe(a.grant, err)
		}
		say("user %d (%s) is an admin\n", u.ID, u.Email)
	case a.revoke != "":
		u, err := m.SetAdmin(ctx, a.revoke, false)
		if err != nil {
			return describe(a.revoke, err)
		}
		say("user %d (%s) is no longer an admin\n", u.ID, u.Email)
		// auth.admins grants the role without a row to clear, so revoking can't take it from a listed account.
		if st, err := m.AdminStatus(ctx, u.ID); err == nil && admins.Is(st) {
			say("but auth.admins still lists %s, so it keeps the role until that changes\n", u.Email)
		}
	case a.disable != "", a.enable != "":
		email, disable := a.enable, false
		if a.disable != "" {
			email, disable = a.disable, true
		}
		u, err := m.AccountByEmail(ctx, email)
		if err != nil {
			return describe(email, err)
		}
		// No actor: this runs inside the deployment, for no account, so only the last-admin rule applies.
		state, err := m.SetAccountDisabled(ctx, admins, 0, u.ID, disable, time.Now())
		if err != nil {
			return describe(email, err)
		}
		if disable {
			say("user %d (%s) is disabled; %d sessions ended\n", u.ID, u.Email, state.EndedSessions)
		} else {
			say("user %d (%s) is enabled\n", u.ID, u.Email)
		}
	case a.list:
		accounts, err := m.AdminAccounts(ctx, admins)
		if err != nil {
			return err
		}
		for _, acct := range accounts {
			if acct.Admin {
				disabled := ""
				if acct.DisabledAt != nil {
					disabled = "\tdisabled"
				}
				say("%d\t%s%s\n", acct.ID, acct.Email, disabled)
			}
		}
	}
	return nil
}

func describe(email string, err error) error {
	if errors.Is(err, models.ErrNoSuchAccount) {
		return fmt.Errorf("%s: %w; create it with useradd, or check the case", email, err)
	}
	return fmt.Errorf("%s: %w", email, err)
}
