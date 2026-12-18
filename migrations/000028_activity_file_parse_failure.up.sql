-- Why the last attempt to read the file failed, one of a few fixed codes (models.ParseFailure); cleared once a workout is made from it, and null for files that failed before this was kept.
ALTER TABLE activity_file
ADD COLUMN parse_failure TEXT;
