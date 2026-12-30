package content

import (
	"errors"
	"io/fs"
	"strings"
	"testing"
)

// Every file reads, every question can be answered, and every version has English.
func TestEveryTextIsWhole(t *testing.T) {
	seen := 0
	err := fs.WalkDir(files, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		seen++
		parts := strings.Split(p, "/")
		version, lang := parts[1], strings.TrimSuffix(parts[2], ".json")
		if parts[0] == "terms" {
			x, err := ReadTerms(version, lang)
			if err != nil || x.Lang != lang || len(x.InShort) == 0 || len(x.Sections) == 0 {
				t.Errorf("%s: %+v, %v", p, x, err)
			}
			return nil
		}
		x, err := ReadTraining(version, lang)
		if err != nil || x.Lang != lang || len(x.Lessons) == 0 || len(x.Questions) == 0 {
			t.Errorf("%s: %+v, %v", p, x, err)
		}
		right := map[string]string{}
		for _, q := range x.Questions {
			found := false
			for _, o := range q.Options {
				found = found || o.ID == q.Right
			}
			if !found || q.Why == "" || right[q.ID] != "" {
				t.Errorf("%s: question %q: right answer, reason or ID", p, q.ID)
			}
			right[q.ID] = q.Right
		}
		if !x.Passed(right) {
			t.Errorf("%s: the right answers do not pass", p)
		}
		return nil
	})
	if err != nil || seen == 0 {
		t.Fatalf("%d files, %v", seen, err)
	}
}

func TestAnswersAreMarked(t *testing.T) {
	x, err := ReadTraining(LatestTraining(), "ms")
	if err != nil {
		t.Fatal(err)
	}
	if x.Lang != Default {
		t.Fatalf("a language without a text answers in %q", x.Lang)
	}
	a := map[string]string{}
	for _, q := range x.Questions {
		a[q.ID] = q.Right
	}
	delete(a, x.Questions[0].ID)
	if x.Passed(a) || x.Passed(nil) {
		t.Fatal("passed with an answer missing")
	}
	a[x.Questions[0].ID] = "leave"
	if x.Passed(a) {
		t.Fatal("passed with a wrong answer")
	}
	for _, v := range []string{"", "1999-01", "..", "../training", "."} {
		if _, err := ReadTerms(v, "en"); !errors.Is(err, ErrNoVersion) {
			t.Errorf("version %q: %v", v, err)
		}
	}
}
