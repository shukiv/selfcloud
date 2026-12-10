// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"errors"
	"testing"

	"github.com/shukiv/selfcloud/internal/id"
)

func TestAPIKeyByID(t *testing.T) {
	t.Parallel()
	s := openTest(t)
	ctx := context.Background()
	acc := newAccountRow(t, s, "A")
	now := Now()
	admin := &APIKey{ID: id.New("key"), Name: "installation", Prefix: "sc_admin_x", Hash: []byte("admin-hash"),
		CreatedAt: now}
	account := &APIKey{ID: id.New("key"), AccountID: acc, Name: "tenant", Prefix: "sc_acct_x",
		Hash: []byte("account-hash"), CreatedAt: now}
	if err := s.Write(ctx, func(tx *Tx) error {
		if err := tx.InsertAPIKey(ctx, admin); err != nil {
			return err
		}
		return tx.InsertAPIKey(ctx, account)
	}); err != nil {
		t.Fatal(err)
	}

	got, err := s.APIKeyByID(ctx, admin.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != admin.ID || got.AccountID != "" || got.Name != admin.Name || got.Prefix != admin.Prefix ||
		string(got.Hash) != "admin-hash" {
		t.Errorf("admin key = %+v", got)
	}
	got, err = s.APIKeyByID(ctx, account.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.AccountID != acc || got.Name != account.Name {
		t.Errorf("account key = %+v", got)
	}
	if _, err := s.APIKeyByID(ctx, id.New("key")); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing key = %v, want ErrNotFound", err)
	}
}
