package reader

import (
	"testing"
	"time"
)

func TestPrivateOutcomeLifecycle(t *testing.T) {
	sp := tempReader(t)
	d := sp.DB
	now := time.Now().UTC()
	issue := func() rankTicket {
		t.Helper()
		settings, err := d.GetSettings()
		if err != nil {
			t.Fatal(err)
		}
		picks := []Post{{ID: 1, Strategy: "adjacent"}}
		sp.prepareSlate(picks, nil, settings, now)
		return sp.tickets[picks[0].Ticket]
	}
	if issue().post != 0 {
		t.Fatal("ticket issued by default")
	}
	on, off := true, false
	if err := d.changeLearning(learningOptions{Exposure: &on}); err != nil {
		t.Fatal(err)
	}
	ticket := issue()
	log := func(action string) {
		t.Helper()
		if err := d.recordOutcome(ticket, action, now); err != nil {
			t.Fatal(err)
		}
	}
	count := func(table string, want int) {
		t.Helper()
		var n int
		if err := d.sql.QueryRow("SELECT count(*) FROM " + table).Scan(&n); err != nil || n != want {
			t.Fatalf("%s got %d want %d: %v", table, n, want, err)
		}
	}
	log("read")
	count("rank_views", 0)
	log("visible")
	log("visible")
	log("read")
	count("rank_views", 1)
	count("outcome_samples", 0)
	if err := d.changeLearning(learningOptions{Outcomes: &on, Experiment: &on}); err != nil {
		t.Fatal(err)
	}
	log("visible")
	count("rank_views", 0)
	ticket = issue()
	if ticket.arm != "fixed" && ticket.arm != "adaptive" {
		t.Fatal("expected a trial arm")
	}
	if ticket.arm != issue().arm {
		t.Fatal("trial assignment changed")
	}
	log("visible")
	log("visible")
	log("save")
	log("read")
	log("read")
	log("dismiss")
	log("restore")
	count("outcome_samples", 3)
	key := rankWeek(now).Format(time.DateOnly)
	pending := map[string]*rankTotals{key: {}}
	if err := collectRankSamples(dPath(t, d), pending); err != nil {
		t.Fatal(err)
	}
	c := pending[key].cells[adjacent]
	if c.accounts != 1 || c.positive != 1 || c.saved != 1 || c.views != 1 || c.dismissed != 0 || pending[key].weeklyRelease() != nil {
		t.Fatalf("unexpected counts: %+v", c)
	}
	for i := int64(2); i < 30; i++ {
		ticket.post = i
		log("visible")
	}
	count("rank_views", 20)
	if err := pruneAccount(dPath(t, d), now.AddDate(0, 0, 14)); err != nil {
		t.Fatal(err)
	}
	count("rank_views", 0)
	count("outcome_samples", 3)
	if err := d.changeLearning(learningOptions{Outcomes: &off}); err != nil {
		t.Fatal(err)
	}
	count("outcome_samples", 0)
	log("visible")
	count("rank_views", 0)
}

func dPath(t *testing.T, d *DB) string {
	t.Helper()
	var path string
	if err := d.sql.QueryRow(`SELECT file FROM pragma_database_list WHERE name='main'`).Scan(&path); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestPerCellThresholds(t *testing.T) {
	var totals rankTotals
	for i := 0; i < 20; i++ {
		totals.cells[adjacent].add(5, 3, 2, 1, 0, 0)
		totals.cells[wildcard].add(4, 4, 4, 0, 0, 0)
		if i < 19 {
			totals.cells[neglected].add(10, 1, 0, 1, 0, 0)
		}
	}
	r := totals.weeklyRelease()
	if r == nil || !r.OutcomesOnly || len(r.Outcomes) != 1 || r.Outcomes[0].Label != "Adjacent" || r.Outcomes[0].Positive != 60 {
		t.Fatalf("bad suppression: %+v", r)
	}
}
