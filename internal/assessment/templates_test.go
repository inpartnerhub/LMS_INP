package assessment

import (
	"context"
	"strings"
	"testing"

	"inpartner-lms/internal/course"
)

// While a retake remains the per-question verdict is withheld
// server-side; the review must not render a lying "Salah (0)" badge on
// every question.
func TestAttemptResultBadgeWhileAnswerKeyHidden(t *testing.T) {
	render := func(hidden bool) string {
		var buf strings.Builder
		err := AttemptResultPage(AttemptResultView{
			Title: "Kuis", CourseTitle: "Kursus", AttemptNumber: 1,
			AnswerKeyHidden: hidden,
			Reviews: []AnswerReview{
				{Prompt: "Soal 1", SelectedText: "Pilihan A", CorrectOptionText: "Pilihan A", IsCorrect: !hidden, PointsAwarded: map[bool]float64{true: 0, false: 10}[hidden]},
				{Prompt: "Soal 2", SelectedText: "", CorrectOptionText: "Pilihan B"},
			},
		}).Render(context.Background(), &buf)
		if err != nil {
			t.Fatalf("render: %v", err)
		}
		return buf.String()
	}

	hidden := render(true)
	if strings.Contains(hidden, "Salah (0)") || strings.Contains(hidden, "Benar (+") {
		t.Error("hidden answer key must not show Benar/Salah badges")
	}
	if !strings.Contains(hidden, "Pembahasan menyusul") {
		t.Error("hidden answer key should show the neutral badge")
	}

	shown := render(false)
	if !strings.Contains(shown, "Benar (+10.0)") {
		t.Error("revealed review should show the Benar badge with points")
	}
	if !strings.Contains(shown, "Tidak dijawab (0)") {
		t.Error("unanswered question should not be labelled Salah")
	}
}

func TestPassingScoreAgainstCourseMinimum(t *testing.T) {
	score := func(v float64) *float64 { return &v }
	cases := []struct {
		name          string
		c             course.Course
		passing       float64
		optional      bool
		wantDefault   float64
		wantBelowNote bool
	}{
		{"minimum above the passing score", course.Course{RequireAssessments: true, MinAssessmentScore: score(80)}, 50, false, 80, true},
		{"equal scores", course.Course{RequireAssessments: true, MinAssessmentScore: score(75)}, 75, false, 75, false},
		{"low minimum keeps the usual default", course.Course{RequireAssessments: true, MinAssessmentScore: score(40)}, 70, false, 70, false},
		{"no minimum", course.Course{RequireAssessments: true}, 50, false, 70, false},
		{"course does not count assessments", course.Course{MinAssessmentScore: score(80)}, 50, false, 70, false},
		{"optional quiz", course.Course{RequireAssessments: true, MinAssessmentScore: score(80)}, 50, true, 80, false},
	}
	for _, tc := range cases {
		if got := defaultPassingScore(tc.c); got != tc.wantDefault {
			t.Errorf("%s: default = %v, want %v", tc.name, got, tc.wantDefault)
		}
		var buf strings.Builder
		in := SaveAssessmentInput{IsRequired: !tc.optional, PassingScore: tc.passing}
		if err := AssessmentFormPage(tc.c, nil, in, nil, nil, "", "").Render(context.Background(), &buf); err != nil {
			t.Fatalf("render: %v", err)
		}
		if got := strings.Contains(buf.String(), "di bawah nilai minimum kursus"); got != tc.wantBelowNote {
			t.Errorf("%s: note shown = %v, want %v", tc.name, got, tc.wantBelowNote)
		}
	}
}
