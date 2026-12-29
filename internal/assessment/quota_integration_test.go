package assessment

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"inpartner-lms/internal/database"
	"inpartner-lms/internal/testdb"

	"github.com/jackc/pgx/v5/pgxpool"
)

type quotaEnv struct {
	t                                               *testing.T
	ctx                                             context.Context
	pool                                            *pgxpool.Pool
	svc                                             *Service
	admin, instructor, outsider, learner            int64
	course, enrollment, assessment, question, right int64
	wrong                                           int64
}

// newQuotaEnv prepares one learner on a published quiz with two attempts and a
// passing score of 50, made of one question worth 60 and one worth 40.
func newQuotaEnv(t *testing.T, courseMinimum any) *quotaEnv {
	t.Helper()
	dbURL := testdb.URL(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	t.Cleanup(cancel)
	pool, err := database.Connect(ctx, dbURL)
	if err != nil {
		t.Fatalf("connect test database: %v", err)
	}
	t.Cleanup(pool.Close)
	e := &quotaEnv{t: t, ctx: ctx, pool: pool, svc: NewService(pool, nil)}
	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	user := func(name, role string) int64 {
		id := e.insert(`INSERT INTO users (email, password_hash, full_name, category, status, organization_name)
			VALUES ($1, 'test-hash', 'Pengguna Uji', 'internal', 'active', 'PT Uji') RETURNING id`, name+"_"+suffix+"@example.test")
		e.exec(`INSERT INTO user_roles (user_id, role_id) SELECT $1, id FROM roles WHERE code = $2`, id, role)
		return id
	}
	e.admin, e.instructor = user("quota_admin", "learning_admin"), user("quota_instructor", "instructor")
	e.outsider, e.learner = user("quota_outsider", "instructor"), user("quota_learner", "learner")
	e.course = e.insert(`INSERT INTO courses (code, slug, title, status, audience, created_by, require_mandatory_lessons, require_assessments, min_assessment_score)
		VALUES ($1, $2, 'Kursus Jatah Uji', 'published', 'all', $3, FALSE, TRUE, $4::numeric) RETURNING id`, "QTA"+suffix, "qta-"+suffix, e.admin, courseMinimum)
	e.exec(`INSERT INTO course_instructors (course_id, user_id) VALUES ($1, $2)`, e.course, e.instructor)
	e.enrollment = e.insert(`INSERT INTO enrollments (user_id, course_id, status) VALUES ($1, $2, 'active') RETURNING id`, e.learner, e.course)
	e.assessment = e.insert(`INSERT INTO assessments (course_id, title, is_required, time_limit_minutes, max_attempts, passing_score, is_published)
		VALUES ($1, 'Kuis Jatah', TRUE, 30, 2, 50, TRUE) RETURNING id`, e.course)
	for i, points := range []int{60, 40} {
		q := e.insert(`INSERT INTO questions (assessment_id, question_type, prompt, points, sort_order) VALUES ($1, 'true_false', 'Soal', $2, $3) RETURNING id`, e.assessment, points, i+1)
		right := e.insert(`INSERT INTO question_options (question_id, option_text, is_correct, sort_order) VALUES ($1, 'Benar', TRUE, 1) RETURNING id`, q)
		wrong := e.insert(`INSERT INTO question_options (question_id, option_text, is_correct, sort_order) VALUES ($1, 'Salah', FALSE, 2) RETURNING id`, q)
		if i == 0 {
			e.question, e.right, e.wrong = q, right, wrong
		}
	}
	return e
}

func (e *quotaEnv) insert(sql string, args ...any) (id int64) {
	e.t.Helper()
	if err := e.pool.QueryRow(e.ctx, sql, args...).Scan(&id); err != nil {
		e.t.Fatalf("insert: %v", err)
	}
	return id
}

func (e *quotaEnv) exec(sql string, args ...any) {
	e.t.Helper()
	if _, err := e.pool.Exec(e.ctx, sql, args...); err != nil {
		e.t.Fatalf("exec: %v", err)
	}
}

func (e *quotaEnv) start() int64 {
	e.t.Helper()
	id, err := e.svc.StartAttempt(e.ctx, e.learner, e.course, e.assessment, "")
	if err != nil {
		e.t.Fatalf("start attempt: %v", err)
	}
	return id
}

// submit answers only the 60-point question.
func (e *quotaEnv) submit(attempt, option int64) {
	e.t.Helper()
	if _, err := e.svc.SubmitAttempt(e.ctx, e.learner, attempt, map[int64]int64{e.question: option}, ""); err != nil {
		e.t.Fatalf("submit attempt: %v", err)
	}
}

func (e *quotaEnv) result(attempt int64) AttemptResultView {
	e.t.Helper()
	res, err := e.svc.GetAttemptResult(e.ctx, e.learner, attempt)
	if err != nil {
		e.t.Fatalf("get result: %v", err)
	}
	for _, r := range res.Reviews {
		if res.AnswerKeyHidden != (r.CorrectOptionText == "") {
			e.t.Fatalf("hidden=%v but key is %q", res.AnswerKeyHidden, r.CorrectOptionText)
		}
	}
	return res
}

func (e *quotaEnv) grant(actor int64) error {
	return e.svc.GrantExtraAttempt(e.ctx, actor, e.assessment, e.enrollment, "")
}

func (e *quotaEnv) grantOffered() bool {
	e.t.Helper()
	_, rows, err := e.svc.ListResultsForManage(e.ctx, e.assessment, 1)
	if err != nil {
		e.t.Fatalf("list results: %v", err)
	}
	offered := 0
	for _, r := range rows {
		if r.CanGrantExtra {
			offered++
		}
	}
	if offered > 1 {
		e.t.Fatalf("the button must appear once per participant, got %d", offered)
	}
	return offered == 1
}

func TestExtraAttemptIntegration(t *testing.T) {
	e := newQuotaEnv(t, nil)

	first := e.start()
	e.submit(first, e.wrong)
	if err := e.grant(e.admin); !errors.Is(err, ErrExtraAttemptNotNeeded) || e.grantOffered() {
		t.Fatalf("grant with an attempt left: err=%v", err)
	}
	if !e.result(first).CanRetry {
		t.Error("a failed learner with an attempt left must be offered a retry")
	}

	// The key stays hidden while any attempt is open.
	second := e.start()
	if res := e.result(first); !res.AnswerKeyHidden || !res.InProgress {
		t.Fatal("answer key must stay hidden while an attempt is open")
	}
	e.submit(second, e.wrong)
	if res := e.result(second); !res.AnswerKeyHidden || !res.Exhausted || res.CanRetry {
		t.Fatalf("exhausted result: hidden=%v exhausted=%v retry=%v", res.AnswerKeyHidden, res.Exhausted, res.CanRetry)
	}
	if _, err := e.svc.StartAttempt(e.ctx, e.learner, e.course, e.assessment, ""); !errors.Is(err, ErrMaxAttemptsReached) {
		t.Fatalf("start beyond quota: %v", err)
	}

	if !e.grantOffered() {
		t.Error("the results page must offer an extra attempt")
	}
	for name, actor := range map[string]int64{"instructor of another course": e.outsider, "the learner": e.learner} {
		if err := e.grant(actor); !errors.Is(err, ErrForbidden) {
			t.Errorf("grant by %s: %v, want ErrForbidden", name, err)
		}
	}

	// Pressing the button several times at once gives one attempt.
	var wg sync.WaitGroup
	errs := make([]error, 4)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = e.grant(e.instructor)
		}()
	}
	wg.Wait()
	granted := 0
	for _, err := range errs {
		if err == nil {
			granted++
		} else if !errors.Is(err, ErrExtraAttemptNotNeeded) {
			t.Errorf("concurrent grant: %v", err)
		}
	}
	if granted != 1 || e.grantOffered() {
		t.Fatalf("granted %d attempts, want 1", granted)
	}
	var audited int
	if err := e.pool.QueryRow(e.ctx, `SELECT COUNT(*) FROM audit_logs WHERE action = 'assessment.extra_attempt_granted' AND entity_id = $1 AND actor_user_id = $2`, e.assessment, e.instructor).Scan(&audited); err != nil || audited != 1 {
		t.Errorf("audit rows = %d, err=%v", audited, err)
	}

	ov, err := e.svc.GetOverviewForLearner(e.ctx, e.learner, e.course, e.assessment)
	if err != nil || !ov.CanStartNew || ov.AttemptsAllowed != 3 || ov.RemainingTries != 1 {
		t.Fatalf("overview after grant: %+v err=%v", ov, err)
	}
	items, err := e.svc.ListLearnerAssessments(e.ctx, e.enrollment, e.course)
	if err != nil || len(items) != 1 || items[0].MaxAttempts != 3 || items[0].Done {
		t.Fatalf("syllabus after grant: %+v err=%v", items, err)
	}

	third := e.start()
	e.submit(third, e.right)
	if res := e.result(third); !res.Passed || res.AnswerKeyHidden || res.CanRetry {
		t.Fatalf("passing result: passed=%v hidden=%v retry=%v", res.Passed, res.AnswerKeyHidden, res.CanRetry)
	}
	if err := e.grant(e.admin); !errors.Is(err, ErrExtraAttemptNotNeeded) {
		t.Errorf("grant after passing: %v", err)
	}
}

func TestPassedQuizIsClosedIntegration(t *testing.T) {
	e := newQuotaEnv(t, nil)
	attempt := e.start()
	e.submit(attempt, e.right)
	if e.result(attempt).AnswerKeyHidden {
		t.Error("the review must open once the quiz is passed")
	}
	if _, err := e.svc.StartAttempt(e.ctx, e.learner, e.course, e.assessment, ""); !errors.Is(err, ErrAlreadyPassed) {
		t.Fatalf("retake after passing: %v, want ErrAlreadyPassed", err)
	}
}

// A pass below the course minimum must stay open, or the learner could never
// raise the average and would be stuck.
func TestPassBelowCourseMinimumStaysOpenIntegration(t *testing.T) {
	e := newQuotaEnv(t, 80)
	first := e.start()
	e.submit(first, e.right) // 60%: passes the quiz, not the course minimum
	if res := e.result(first); !res.Passed || !res.AnswerKeyHidden || !res.CanRetry {
		t.Fatalf("passed=%v hidden=%v retry=%v", res.Passed, res.AnswerKeyHidden, res.CanRetry)
	}
	e.submit(e.start(), e.right)
	if !e.grantOffered() {
		t.Fatal("a learner below the course minimum must be able to get another attempt")
	}
	if err := e.grant(e.instructor); err != nil {
		t.Fatalf("grant: %v", err)
	}
	e.start()
}

// The course minimum is an average: a quiz below it is finished once the other
// required quizzes lift the average, and not before.
func TestCourseAverageClosesPassedQuizIntegration(t *testing.T) {
	e := newQuotaEnv(t, 75)
	first := e.start()
	e.submit(first, e.right) // 60%
	e.submit(e.start(), e.right)

	other := e.insert(`INSERT INTO assessments (course_id, title, is_required, time_limit_minutes, max_attempts, passing_score, is_published)
		VALUES ($1, 'Kuis Kedua', TRUE, 30, 2, 50, TRUE) RETURNING id`, e.course)
	third := e.insert(`INSERT INTO assessments (course_id, title, is_required, time_limit_minutes, max_attempts, passing_score, is_published)
		VALUES ($1, 'Kuis Ketiga', TRUE, 30, 2, 50, TRUE) RETURNING id`, e.course)
	score := func(assessment int64, percentage int) {
		e.exec(`INSERT INTO assessment_attempts (assessment_id, enrollment_id, course_id, attempt_number, status, started_at, expires_at, submitted_at, score, max_score, percentage, passed)
			VALUES ($1, $2, $4, 1, 'submitted', NOW(), NOW() + INTERVAL '30 minutes', NOW(), $3::int, 100, $3::int, TRUE)`, assessment, e.enrollment, percentage, e.course)
	}
	open := func(when string, want bool) {
		t.Helper()
		if res := e.result(first); res.Exhausted != want || res.AnswerKeyHidden != want || e.grantOffered() != want {
			t.Fatalf("%s: exhausted=%v hidden=%v, want %v", when, res.Exhausted, res.AnswerKeyHidden, want)
		}
		items, err := e.svc.ListLearnerAssessments(e.ctx, e.enrollment, e.course)
		if err != nil {
			t.Fatal(err)
		}
		for _, it := range items {
			if it.ID == e.assessment && it.Done == want {
				t.Fatalf("%s: syllabus done=%v", when, it.Done)
			}
		}
	}

	score(other, 100)
	open("one quiz still without a result", true) // 60 and 100 average 80, but the third can lower it
	score(third, 80)
	open("average of 80 reached", false)
	if err := e.grant(e.admin); !errors.Is(err, ErrExtraAttemptNotNeeded) {
		t.Errorf("grant with the average reached: %v", err)
	}

	// A completed course asks for nothing more, also when its rule changes later.
	e.exec(`UPDATE courses SET min_assessment_score = 95 WHERE id = $1`, e.course)
	open("higher minimum", true)
	e.exec(`UPDATE enrollments SET status = 'completed', completed_at = NOW() WHERE id = $1`, e.enrollment)
	open("completed course", false)
}
