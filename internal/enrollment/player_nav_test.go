package enrollment

import (
	"testing"

	"inpartner-lms/internal/lesson"
	"inpartner-lms/internal/module"
)

// Two modules: lessons 1, 2 (optional 3) with quiz 10, then lessons 4, 5, and
// final quiz 20.
func navFixture(active int64, done ...int64) PlayerVM {
	l := func(id int64, mandatory bool) lesson.Lesson { return lesson.Lesson{ID: id, IsMandatory: mandatory} }
	firstModule := int64(1)
	vm := PlayerVM{
		Curriculum: []lesson.CurriculumModule{
			{Module: module.Module{ID: 1}, Lessons: []lesson.Lesson{l(1, true), l(2, true), l(3, false)}},
			{Module: module.Module{ID: 2}, Lessons: []lesson.Lesson{l(4, true), l(5, true)}},
		},
		Assessments: []CourseAssessmentItem{
			{ID: 20, MaxAttempts: 2},
			{ID: 10, ModuleID: &firstModule, MaxAttempts: 2},
		},
		LessonProgress: map[int64]string{},
	}
	vm.Progress.RequireMandatoryLessons = true
	for _, id := range done {
		vm.LessonProgress[id] = "completed"
	}
	for _, mod := range vm.Curriculum {
		for i := range mod.Lessons {
			if mod.Lessons[i].ID == active {
				vm.ActiveLesson = &mod.Lessons[i]
			}
		}
	}
	return vm
}

func TestNextStep(t *testing.T) {
	quizDone := func(vm PlayerVM, id int64) PlayerVM {
		for i := range vm.Assessments {
			if vm.Assessments[i].ID == id {
				vm.Assessments[i].Done = true
			}
		}
		return vm
	}
	exhausted := navFixture(3, 1, 2)
	exhausted.Assessments[1].AttemptsUsed = 2
	passed := quizDone(quizDone(navFixture(5, 1, 2, 3, 4, 5), 10), 20)
	passed.Progress.IsCompleted = true

	for _, tc := range []struct {
		name       string
		vm         PlayerVM
		completing bool
		lesson     bool
		id         int64 // 0 = no step
	}{
		{"next lesson", navFixture(1), true, true, 2},
		{"module quiz comes before the next module", navFixture(3, 1, 2), true, false, 10},
		{"locked module quiz is skipped", navFixture(3, 1), true, true, 4},
		{"passed module quiz is skipped", quizDone(navFixture(3, 1, 2), 10), true, true, 4},
		{"quiz without attempts left is skipped", exhausted, true, true, 4},
		{"finishing the last lesson opens the final quiz", quizDone(navFixture(5, 1, 2, 4), 10), true, false, 20},
		{"skipping the last lesson does not", quizDone(navFixture(5, 1, 2, 4), 10), false, false, 0},
		{"unfinished lesson behind comes back", navFixture(5, 1, 4), true, true, 2},
		{"passed course has nothing left", passed, false, false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := tc.vm.nextStep(tc.completing)
			if tc.id == 0 {
				if got != nil {
					t.Fatalf("got %+v, want none", got)
				}
				return
			}
			if got == nil || got.ID != tc.id || got.Lesson != tc.lesson {
				t.Fatalf("got %+v, want lesson=%v id=%d", got, tc.lesson, tc.id)
			}
		})
	}
}

// An open quiz behind the last lesson is offered once nothing else is ahead.
func TestNextStepReturnsToSkippedQuiz(t *testing.T) {
	vm := navFixture(5, 1, 2, 4, 5)
	vm.Assessments[0].Done = true
	if got := vm.nextStep(false); got == nil || got.ID != 10 {
		t.Fatalf("got %+v, want quiz 10", got)
	}
}

func TestResumeLesson(t *testing.T) {
	for _, tc := range []struct {
		name   string
		done   []int64
		passed bool
		want   int64
	}{
		{"fresh start", nil, false, 1},
		{"first unfinished mandatory lesson", []int64{1, 2}, false, 4},
		{"then optional ones", []int64{1, 2, 4, 5}, false, 3},
		{"all finished leads to the quizzes", []int64{1, 2, 3, 4, 5}, false, 5},
		{"passed course opens at the start", []int64{1, 2, 4, 5}, true, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			vm := navFixture(1, tc.done...)
			if got := resumeLesson(vm.Curriculum, vm.LessonProgress, tc.passed); got == nil || got.ID != tc.want {
				t.Fatalf("got %+v, want %d", got, tc.want)
			}
		})
	}
	if resumeLesson(nil, nil, false) != nil {
		t.Error("an empty course has no lesson to open")
	}
}
