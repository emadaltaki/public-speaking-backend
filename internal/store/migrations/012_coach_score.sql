-- The coach's own rating of a talk, out of 10, next to the AI's.
ALTER TABLE coach_recordings ADD COLUMN IF NOT EXISTS coach_score SMALLINT CHECK (coach_score BETWEEN 1 AND 10);
