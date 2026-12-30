package main

import (
	"bytes"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"gitea.deepak.science/deepak/taiga/internal/models"
	"gitea.deepak.science/deepak/taiga/internal/testsupport"
)

func TestDisableAndEnable(t *testing.T) {
	m := testsupport.NewModel(t)
	admins := models.NewAdmins(nil)
	for _, email := range []string{"root@example.com", "alice@example.com"} {
		_, err := m.CreateUser(t.Context(), &models.CreateUserRequest{Email: email, DisplayName: email, Password: "password123"})
		require.NoError(t, err)
	}
	var out bytes.Buffer
	require.NoError(t, run(t.Context(), m, admins, action{grant: "root@example.com"}, &out))

	err := run(t.Context(), m, admins, action{disable: "root@example.com"}, &out)
	assert.ErrorIs(t, err, models.ErrLastAdmin)

	out.Reset()
	require.NoError(t, run(t.Context(), m, admins, action{disable: "alice@example.com"}, &out))
	assert.Contains(t, out.String(), "is disabled")
	u, err := m.AccountByEmail(t.Context(), "alice@example.com")
	require.NoError(t, err)
	_, err = m.StartBrowserSession(t.Context(), u.ID, time.Now())
	assert.ErrorIs(t, err, models.ErrAccountDisabled)

	out.Reset()
	require.NoError(t, run(t.Context(), m, admins, action{enable: "alice@example.com"}, &out))
	assert.Contains(t, out.String(), "is enabled")

	err = run(t.Context(), m, admins, action{disable: "nobody@example.com"}, &out)
	assert.ErrorIs(t, err, models.ErrNoSuchAccount)
}
