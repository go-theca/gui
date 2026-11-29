// SPDX-License-Identifier: BSD-3-Clause

package view

import (
	"os"
	"testing"

	"github.com/go-theca/gui/internal/viewmodel"
)

// The tests must not watch the real session: a CI runner has none, and a share
// fails closed without one.
func TestMain(m *testing.M) {
	restore := viewmodel.UseQuietSession()
	code := m.Run()
	restore()
	os.Exit(code)
}
