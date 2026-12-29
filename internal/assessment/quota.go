package assessment

import (
	"context"
	"errors"
	"fmt"

	"inpartner-lms/internal/audit"
	"inpartner-lms/internal/database"

	"github.com/jackc/pgx/v5"
)

// quizDoneSQL reports, over the grouped attempts aa of one enrollment, that
// assessment a of course c needs no further attempt. It must be passed. When
// the course also asks for a minimum average, one of these must hold too: the
// best score reaches it, the average over all required quizzes does, or the
// course is completed. Otherwise a retake stays open, or the learner could
// never raise the average. A required quiz without a result counts as 0 here,
// so a quiz never closes on an average that a later quiz can still pull down.
//
// enrollmentID is the SQL expression that names the enrollment.
func quizDoneSQL(enrollmentID string) string {
	return `
	(COALESCE(BOOL_OR(aa.passed) FILTER (WHERE aa.status = 'submitted'), FALSE)
	 AND (NOT (c.require_assessments AND a.is_required)
	      OR c.min_assessment_score IS NULL
	      OR COALESCE(MAX(aa.percentage) FILTER (WHERE aa.status = 'submitted'), 0) >= c.min_assessment_score
	      OR EXISTS (SELECT 1 FROM enrollments done_e
	                 WHERE done_e.id = ` + enrollmentID + ` AND done_e.status = 'completed')
	      OR (SELECT AVG(COALESCE((SELECT MAX(best.percentage) FROM assessment_attempts best
	                               WHERE best.assessment_id = req.id AND best.enrollment_id = ` + enrollmentID + `
	                                 AND best.status = 'submitted'), 0))
	          FROM assessments req
	          WHERE req.course_id = a.course_id AND req.is_required AND req.is_published) >= c.min_assessment_score))`
}

// attemptQuota is where one enrollment stands on one assessment.
type attemptQuota struct {
	Allowed    int // max_attempts plus extra attempts granted
	Used       int
	Passed     bool
	Done       bool // see quizDoneSQL
	InProgress bool
}

func (q attemptQuota) remaining() int {
	return max(q.Allowed-q.Used, 0)
}

func (q attemptQuota) canStart() bool {
	return !q.Done && !q.InProgress && q.Used < q.Allowed
}

// exhausted means only an extra attempt from an instructor can help.
func (q attemptQuota) exhausted() bool {
	return !q.Done && !q.InProgress && q.Used >= q.Allowed
}

// answerKeyVisible holds the key back until no attempt can follow. Used-up
// attempts are not enough: an extra one may still be granted.
func (q attemptQuota) answerKeyVisible() bool {
	return q.Done && !q.InProgress
}

func loadAttemptQuota(ctx context.Context, q prereqQuerier, assessmentID, enrollmentID int64) (attemptQuota, error) {
	sql := `
		SELECT a.max_attempts + (SELECT COUNT(*) FROM assessment_extra_attempts x
		                         WHERE x.assessment_id = a.id AND x.enrollment_id = $2)::int,
		       COUNT(aa.id)::int,
		       COALESCE(BOOL_OR(aa.passed) FILTER (WHERE aa.status = 'submitted'), FALSE),
		       ` + quizDoneSQL("$2") + `,
		       COALESCE(BOOL_OR(aa.status = 'in_progress'), FALSE)
		FROM assessments a
		JOIN courses c ON c.id = a.course_id
		LEFT JOIN assessment_attempts aa ON aa.assessment_id = a.id AND aa.enrollment_id = $2
		WHERE a.id = $1
		GROUP BY a.id, c.id
	`
	var out attemptQuota
	err := q.QueryRow(ctx, sql, assessmentID, enrollmentID).Scan(&out.Allowed, &out.Used, &out.Passed, &out.Done, &out.InProgress)
	if errors.Is(err, pgx.ErrNoRows) {
		return attemptQuota{}, ErrNotFound
	}
	if err != nil {
		return attemptQuota{}, fmt.Errorf("load attempt quota: %w", err)
	}
	return out, nil
}

// GrantExtraAttempt gives one participant one more attempt after all of theirs
// are used without passing. It is refused in any other state, so pressing the
// button twice never stacks up attempts.
func (s *Service) GrantExtraAttempt(ctx context.Context, actorID, assessmentID, enrollmentID int64, ip string) error {
	return database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		// Same enrollment lock as StartAttempt, so both see a settled count.
		var (
			participantID, courseID int64
			status                  string
		)
		err := tx.QueryRow(ctx, `
			SELECT e.user_id, e.course_id, e.status
			FROM enrollments e
			JOIN assessments a ON a.course_id = e.course_id
			WHERE e.id = $1 AND a.id = $2
			FOR UPDATE OF e
		`, enrollmentID, assessmentID).Scan(&participantID, &courseID, &status)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("lock enrollment for extra attempt: %w", err)
		}
		if err := ensureCanManageTx(ctx, tx, actorID, courseID); err != nil {
			return err
		}
		if participantID == actorID {
			return ErrForbidden
		}
		if status != "active" && status != "completed" {
			return ErrExtraAttemptNotNeeded
		}
		quota, err := loadAttemptQuota(ctx, tx, assessmentID, enrollmentID)
		if err != nil {
			return err
		}
		if !quota.exhausted() {
			return ErrExtraAttemptNotNeeded
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO assessment_extra_attempts (assessment_id, enrollment_id, course_id, granted_by)
			VALUES ($1, $2, $3, $4)
		`, assessmentID, enrollmentID, courseID, actorID); err != nil {
			return fmt.Errorf("insert extra attempt: %w", err)
		}
		return audit.Write(ctx, tx, audit.Entry{
			ActorUserID: &actorID,
			Action:      "assessment.extra_attempt_granted",
			EntityType:  "assessment",
			EntityID:    &assessmentID,
			Metadata:    map[string]any{"enrollment_id": enrollmentID, "user_id": participantID, "attempts_allowed": quota.Allowed + 1},
			IPAddress:   ip,
		})
	})
}
