-- The user's title for a workout, a correction like sport_override: reprocessing names the workout this instead of deriving a name. Empty when not renamed.
ALTER TABLE workouts
ADD COLUMN name_override VARCHAR(200) NOT NULL DEFAULT '';
