-- +goose Up
-- Extra quiz attempts granted to one participant. Each row is one more try on
-- top of assessments.max_attempts, which stays frozen once attempts exist.

CREATE TABLE assessment_extra_attempts (
    id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    assessment_id BIGINT NOT NULL,
    enrollment_id BIGINT NOT NULL,
    course_id BIGINT NOT NULL,
    granted_by BIGINT REFERENCES users(id) ON DELETE SET NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    -- course_id ties both sides to the same course.
    CONSTRAINT fk_extra_attempts_assessment_course FOREIGN KEY (assessment_id, course_id)
        REFERENCES assessments(id, course_id) ON DELETE CASCADE,
    CONSTRAINT fk_extra_attempts_enrollment_course FOREIGN KEY (enrollment_id, course_id)
        REFERENCES enrollments(id, course_id) ON DELETE CASCADE
);

CREATE INDEX idx_extra_attempts_assessment_enrollment ON assessment_extra_attempts (assessment_id, enrollment_id);
CREATE INDEX idx_extra_attempts_enrollment ON assessment_extra_attempts (enrollment_id);

-- +goose Down
DROP TABLE IF EXISTS assessment_extra_attempts;
