// SPDX-License-Identifier: AGPL-3.0-or-later

package database

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/cepalle/fushinban/internal/domain"
)

func TestOf(t *testing.T) {
	for url, want := range map[string]string{
		"postgres://u:s3cret@db/fushinban":                "PostgreSQL",
		"postgresql://db/fushinban":                       "PostgreSQL",
		"host=db user=u password=s3cret":                  "PostgreSQL",
		"host=::1 user=u password=s3cret":                 "PostgreSQL",
		" mysql://u:s3cret@db/fushinban":                  "MySQL",
		"MariaDB://u:s3cret@db/fushinban":                 "MariaDB",
		"mongodb://u:s3cret@a,b,c/fushinban?replicaSet=r": "MongoDB",
		"mongodb+srv://u:s3cret@db/fushinban":             "MongoDB",
		"sqlite:/var/lib/fushinban/fushinban.db":          "SQLite",
		"sqlite:C:/fushinban.db":                          "SQLite",
		"oracle://u:s3cret@db/fushinban":                  "Oracle",
		"redis://u:s3cret@db":                             "",
		"oops://u:s3cret@db":                              "",
		"u:s3cret@db":                                     "",
		"fushinban":                                       "",
	} {
		got, err := Of(url)
		if got.Name != want || (err == nil) != (want != "") {
			t.Errorf("Of(%q) = %q, %v, want %q", url, got.Name, err, want)
		}
		if err != nil && strings.Contains(err.Error(), "s3cret") {
			t.Errorf("Of(%q) tells the password: %v", url, err)
		}
	}
}

func TestOpen_SQLite(t *testing.T) {
	url := "sqlite:" + filepath.ToSlash(filepath.Join(t.TempDir(), "with space", "..", "fushinban.db"))
	d, err := Of(url)
	if err != nil || d.Shared {
		t.Fatalf("%+v, %v", d, err)
	}
	for _, create := range []bool{true, false} {
		st, err := d.Open(t.Context(), url, Options{AutoMigrate: create})
		if err != nil {
			t.Fatal(err)
		}
		if create {
			err = st.UpsertHostStatus(t.Context(), domain.HostStatus{Name: "h"})
		} else {
			_, err = st.GetHost(t.Context(), "h")
		}
		if err != nil {
			t.Fatal(err)
		}
		st.Close()
	}
}
