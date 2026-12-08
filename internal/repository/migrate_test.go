package repository

import "testing"

func TestToPgx5URL(t *testing.T) {
	cases := map[string]string{
		"postgres://u:p@h:5432/db?sslmode=disable":   "pgx5://u:p@h:5432/db?sslmode=disable",
		"postgresql://u:p@h:5432/db?sslmode=disable": "pgx5://u:p@h:5432/db?sslmode=disable",
		"pgx5://u:p@h/db": "pgx5://u:p@h/db",
	}
	for in, want := range cases {
		got, err := toPgx5URL(in)
		if err != nil || got != want {
			t.Errorf("toPgx5URL(%q) = %q, %v; want %q", in, got, err, want)
		}
	}

	if _, err := toPgx5URL("mysql://u:p@h/db"); err == nil {
		t.Error("expected error for non-postgres URL")
	}
}
