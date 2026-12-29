package enrollment

import (
	"fmt"

	"inpartner-lms/internal/lesson"
)

// playerStep is where the learner goes next: a lesson or a quiz.
type playerStep struct {
	Lesson bool
	ID     int64
	Title  string
	Label  string
}

func (s playerStep) url(courseID int64) string {
	if s.Lesson {
		return fmt.Sprintf("/learn/courses/%d/lessons/%d", courseID, s.ID)
	}
	return fmt.Sprintf("/learn/courses/%d/assessments/%d", courseID, s.ID)
}

// formField names the hidden field that carries this step to the completion
// handler, which builds the address itself instead of trusting a URL.
func (s playerStep) formField() string {
	if s.Lesson {
		return "next_lesson"
	}
	return "next_assessment"
}

// resumeLesson picks the lesson to open when none was asked for: the first
// unfinished mandatory lesson, then the first unfinished one. With everything
// finished it is the last lesson, which leads on to the quizzes, or the first
// one again once the course is passed.
func resumeLesson(curriculum []lesson.CurriculumModule, progress map[int64]string, coursePassed bool) *lesson.Lesson {
	var first, last, optional *lesson.Lesson
	for m := range curriculum {
		for i := range curriculum[m].Lessons {
			l := &curriculum[m].Lessons[i]
			if first == nil {
				first = l
			}
			last = l
			if progress[l.ID] == "completed" {
				continue
			}
			if l.IsMandatory && !coursePassed {
				return l
			}
			if optional == nil {
				optional = l
			}
		}
	}
	switch {
	case coursePassed:
		return first
	case optional != nil:
		return optional
	default:
		return last
	}
}

// nextStep finds what follows the active lesson in syllabus order: lessons,
// each module's quizzes after its lessons, then the final quizzes. A quiz is
// offered only when it can be worked on now. With nothing left ahead it points
// back to whatever was skipped. completing counts the active lesson as done.
func (vm PlayerVM) nextStep(completing bool) *playerStep {
	if vm.ActiveLesson == nil {
		return nil
	}
	activeID := vm.ActiveLesson.ID
	finished := func(id int64) bool {
		return vm.LessonProgress[id] == "completed" || (completing && id == activeID)
	}
	coursePassed := vm.Progress.IsCompleted || vm.Enrollment.Status == "completed"

	// Mirrors the server rule: a module quiz needs that module's mandatory
	// lessons, a final quiz needs all of them.
	ready := func(modules []lesson.CurriculumModule) bool {
		if !vm.Progress.RequireMandatoryLessons {
			return true
		}
		for _, mod := range modules {
			for _, l := range mod.Lessons {
				if l.IsMandatory && !finished(l.ID) {
					return false
				}
			}
		}
		return true
	}

	var skippedLesson, skippedQuiz *playerStep
	passedActive := false
	quizStep := func(quizzes []CourseAssessmentItem, modules []lesson.CurriculumModule) *playerStep {
		if coursePassed || !ready(modules) {
			return nil
		}
		for _, q := range quizzes {
			if q.Done || (!q.HasInProgress && q.AttemptsUsed >= q.MaxAttempts) {
				continue
			}
			step := &playerStep{ID: q.ID, Title: q.Title, Label: "Lanjut ke kuis"}
			if passedActive {
				return step
			}
			if skippedQuiz == nil {
				skippedQuiz = step
			}
		}
		return nil
	}

	for i, mod := range vm.Curriculum {
		for _, l := range mod.Lessons {
			switch {
			case l.ID == activeID:
				passedActive = true
			case passedActive:
				return &playerStep{Lesson: true, ID: l.ID, Title: l.Title, Label: "Materi berikutnya"}
			case skippedLesson == nil && l.IsMandatory && !finished(l.ID):
				skippedLesson = &playerStep{Lesson: true, ID: l.ID, Title: l.Title, Label: "Materi yang belum selesai"}
			}
		}
		if step := quizStep(moduleAssessments(vm.Assessments, mod.Module.ID), vm.Curriculum[i:i+1]); step != nil {
			return step
		}
	}
	if step := quizStep(finalAssessments(vm.Assessments, vm.Curriculum), vm.Curriculum); step != nil {
		return step
	}
	if coursePassed {
		return nil
	}
	if skippedLesson != nil {
		return skippedLesson
	}
	return skippedQuiz
}
