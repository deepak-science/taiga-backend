package models

import (
	"context"
	"errors"
	"time"

	"gitea.deepak.science/deepak/taiga/internal/db"
)

// ErrAccountDisabled means an admin has disabled the account: it keeps its data, but nothing signs in to it until it's enabled again.
var ErrAccountDisabled = errors.New("this account is disabled")

// ErrDisableSelf means an admin asked to disable their own account, which would leave them locked out of undoing it.
var ErrDisableSelf = errors.New("you can't disable your own account")

// ErrLastAdmin means disabling the account would leave the deployment without an enabled admin.
var ErrLastAdmin = errors.New("that is the last enabled admin; make another admin first")

// accountEnabled is asked before any session is started for the account: ErrAccountDisabled once an admin has disabled it.
func accountEnabled(ctx context.Context, q db.Querier, userID int32) error {
	disabledAt, err := q.GetUserDisabledAt(ctx, userID)
	if err != nil {
		return err
	}
	if disabledAt.Valid {
		return ErrAccountDisabled
	}
	return nil
}

// accountDisabled is whether an admin has disabled the account, for background work to stop at.
func accountDisabled(ctx context.Context, q db.Querier, userID int32) (bool, error) {
	err := accountEnabled(ctx, q, userID)
	if errors.Is(err, ErrAccountDisabled) {
		return true, nil
	}
	return false, err
}

// AccountEnabled is ErrAccountDisabled once an admin has disabled the account, for a flow started before then that is about to call out for it.
func (m *storeModel) AccountEnabled(ctx context.Context, userID int32) error {
	q, err := m.store.GetQuerier()
	if err != nil {
		return err
	}
	return accountEnabled(ctx, q, userID)
}

// AccountState is whether an account is disabled, and what disabling it ended.
type AccountState struct {
	ID int32 `json:"id"`
	// When it was disabled; null while it's enabled.
	DisabledAt *time.Time `json:"disabled_at"`
	// The sessions disabling it ended, its browsers' sign-ins included; 0 when enabling.
	EndedSessions int64 `json:"ended_sessions"`
}

// SetAccountDisabled disables or enables the account userID on behalf of actorID (0 for cmd/admin, which acts for no account).
// Disabling ends every session the account has, and keeps its data; one already disabled keeps the time it was first disabled.
// It's ErrDisableSelf for the actor's own account and ErrLastAdmin for the last enabled admin; not-found for an unknown account.
// The actor's and the account's rows are locked, lower id first, so two admins disabling each other can't both succeed.
func (m *storeModel) SetAccountDisabled(ctx context.Context, admins Admins, actorID, userID int32, disabled bool, now time.Time) (*AccountState, error) {
	if disabled && actorID == userID {
		return nil, ErrDisableSelf
	}
	out := &AccountState{ID: userID}
	err := m.store.InTx(ctx, func(q db.Querier) error {
		locks := []int32{userID}
		if actorID != 0 && actorID != userID {
			locks = append(locks, actorID)
			if actorID < userID {
				locks[0], locks[1] = actorID, userID
			}
		}
		for _, id := range locks {
			if err := q.LockUser(ctx, id); err != nil {
				return err
			}
		}
		if actorID != 0 {
			// The actor passed the token check before taking the lock; another admin may have disabled them since.
			if err := accountEnabled(ctx, q, actorID); err != nil {
				return err
			}
		}
		target, err := q.GetUserAdmin(ctx, userID)
		if err != nil {
			return err
		}
		if !disabled {
			_, err := q.EnableUser(ctx, userID)
			return err
		}
		already, err := q.GetUserDisabledAt(ctx, userID)
		if err != nil {
			return err
		}
		// A disabled admin isn't counted as one, so disabling it again only ends whatever sessions it has.
		if !already.Valid && admins.Is(target) {
			candidates, err := q.ListEnabledAdminCandidates(ctx)
			if err != nil {
				return err
			}
			others := 0
			for _, c := range candidates {
				if c.ID != userID && admins.Is(&AdminStatus{Email: c.Email, EmailVerified: c.EmailVerified, IsAdmin: c.IsAdmin}) {
					others++
				}
			}
			if others == 0 {
				return ErrLastAdmin
			}
		}
		if _, err := q.DisableUser(ctx, &db.DisableUserParams{ID: userID, DisabledAt: timestamptz(now)}); err != nil {
			return err
		}
		disabledAt, err := q.GetUserDisabledAt(ctx, userID)
		if err != nil {
			return err
		}
		t := disabledAt.Time.UTC()
		out.DisabledAt = &t
		out.EndedSessions, err = q.DeleteCliSessionsByUser(ctx, userID)
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
