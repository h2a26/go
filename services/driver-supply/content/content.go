// Package content holds the driver's lesson and the terms (driver-supply TSD §5.10,
// DRV-BR-16): one file per version and language, reviewed like code and built into the
// binary. A language without a file answers in English.
package content

import (
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"slices"
)

//go:embed training terms
var files embed.FS

// Default is the language every text exists in.
const Default = "en"

// ErrNoVersion is a version without a file.
var ErrNoVersion = errors.New("no such version")

// Lesson is one page of the lesson.
type Lesson struct{ ID, Title, Text, Icon string }

// Option is one answer to a question.
type Option struct{ ID, Text string }

// Question has one right answer; Why explains it after a wrong one.
type Question struct {
	ID, Text string
	Options  []Option
	Right    string
	Why      string
}

// Training is a version of the lesson in one language.
type Training struct {
	Version   string `json:"-"`
	Lang      string `json:"-"`
	Lessons   []Lesson
	Questions []Question
}

// Point is one of the terms in short.
type Point struct{ Title, Text, Icon string }

// Section is a part of the whole text.
type Section struct{ Title, Text string }

// Terms is a version of the terms in one language.
type Terms struct {
	Version string `json:"-"`
	Lang    string `json:"-"`
	// Draft is true until legal has written the text.
	Draft    bool
	InShort  []Point
	Sections []Section
}

// LatestTraining is the lesson's current version.
func LatestTraining() string {
	entries, err := fs.ReadDir(files, "training")
	if err != nil || len(entries) == 0 {
		return ""
	}
	return entries[len(entries)-1].Name() // YYYY-MM names, read in order
}

// ReadTraining reads a version of the lesson in lang, or in English.
func ReadTraining(version, lang string) (Training, error) {
	var t Training
	l, err := read("training", version, lang, &t)
	t.Version, t.Lang = version, l
	return t, err
}

// ReadTerms reads a version of the terms in lang, or in English.
func ReadTerms(version, lang string) (Terms, error) {
	var t Terms
	l, err := read("terms", version, lang, &t)
	t.Version, t.Lang = version, l
	return t, err
}

// Passed marks the answers, question ID to option ID: every question, all right.
func (t Training) Passed(answers map[string]string) bool {
	return len(t.Questions) > 0 && !slices.ContainsFunc(t.Questions, func(q Question) bool { return answers[q.ID] != q.Right })
}

func read(kind, version, lang string, into any) (string, error) {
	if version == "" || path.Base(version) != version || version == ".." || version == "." {
		return "", ErrNoVersion
	}
	switch lang {
	case "ms", "zh":
	default:
		lang = Default
	}
	b, err := files.ReadFile(path.Join(kind, version, lang+".json"))
	if errors.Is(err, fs.ErrNotExist) && lang != Default {
		lang = Default
		b, err = files.ReadFile(path.Join(kind, version, lang+".json"))
	}
	if errors.Is(err, fs.ErrNotExist) {
		return "", fmt.Errorf("%s %s: %w", kind, version, ErrNoVersion)
	}
	if err != nil {
		return "", err
	}
	return lang, json.Unmarshal(b, into)
}
