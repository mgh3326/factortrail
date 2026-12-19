package predictions

import (
	"strings"
	"testing"
)

const structurePracticeMigration = "0033_chart_practice_structure"

func TestStructurePracticeMigrationIsEmbedded(t *testing.T) {
	all, err := Migrations()
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range all {
		if m.Version != structurePracticeMigration {
			continue
		}
		for _, want := range []string{
			"CREATE TABLE factortrail.chart_practice_structure",
			"CREATE UNIQUE INDEX chart_practice_structure_step",
			"expected_state text NOT NULL",
			"rule_version text NOT NULL",
			"chart_practice_stamp",
			"chart_practice_append_only",
		} {
			if !strings.Contains(m.SQL, want) {
				t.Errorf("%s missing %q", m.Version, want)
			}
		}
		down, err := migrationFiles.ReadFile("migrations/down/" + structurePracticeMigration + ".sql")
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(down), "DROP TABLE factortrail.chart_practice_structure") {
			t.Errorf("down migration does not drop the table")
		}
		return
	}
	t.Fatal("0033_chart_practice_structure is not embedded")
}
