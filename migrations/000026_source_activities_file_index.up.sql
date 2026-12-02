-- The walk back looks for workouts not yet tied to a source's activity by their file.
CREATE INDEX idx_source_activities_file ON source_activities (user_id, kind, activity_file_id);
