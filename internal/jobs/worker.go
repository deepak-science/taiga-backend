// Package jobs runs queued background work (the jobs table) inside the server process.
package jobs

import (
	"context"
	"errors"
	"fmt"
	"log"
	"runtime"
	"strings"
	"time"

	"gitea.deepak.science/deepak/taiga/internal/filerepo"
	"gitea.deepak.science/deepak/taiga/internal/metrics"
	"gitea.deepak.science/deepak/taiga/internal/models"
	"gitea.deepak.science/deepak/taiga/internal/sources"
	"gitea.deepak.science/deepak/taiga/internal/tokens"
	"gitea.deepak.science/deepak/taiga/internal/weather"
	"gitea.deepak.science/deepak/taiga/internal/workouts"
)

const (
	// MaxAttempts before a job that keeps failing goes dead.
	MaxAttempts = models.JobMaxAttempts
	// Lease is how long a claimed job may run before another worker may assume this one crashed and claim it again.
	Lease        = 5 * time.Minute
	baseBackoff  = 30 * time.Second
	pollInterval = 2 * time.Second
	keepDone     = 7 * 24 * time.Hour
	pruneEvery   = time.Hour
)

type Worker struct {
	m        models.Model
	fileRepo filerepo.FileRepo
	// Sources runs sync_source jobs; nil turns importing from sources off.
	Sources *sources.Manager
	// Weather is where fetch_weather jobs ask; nil turns weather off.
	Weather weather.Provider
	// Now is the clock, swappable in tests.
	Now func() time.Time
}

func NewWorker(m models.Model, fileRepo filerepo.FileRepo) *Worker {
	return &Worker{m: m, fileRepo: fileRepo, Now: time.Now}
}

// Run enqueues stale workouts, then works the queue until ctx is cancelled.
func (w *Worker) Run(ctx context.Context) {
	if n, err := w.m.EnqueueStaleWorkouts(ctx, w.Now()); err != nil {
		log.Printf("jobs: could not enqueue stale workouts: %v", err)
	} else if n > 0 {
		log.Printf("jobs: enqueued %d workouts for reprocessing (processor %s)", n, workouts.ProcessorVersion)
	}

	var lastPrune time.Time
	for {
		if w.Now().Sub(lastPrune) > pruneEvery {
			if _, err := w.m.PruneJobs(ctx, w.Now().Add(-keepDone)); err != nil {
				log.Printf("jobs: could not prune finished jobs: %v", err)
			}
			if err := w.m.PruneCLIAuth(ctx, w.Now()); err != nil {
				log.Printf("jobs: could not prune CLI sign-ins and sessions: %v", err)
			}
			w.SweepWeather(ctx)
			w.SweepSources(ctx)
			lastPrune = w.Now()
		}
		// Drain what's due before sleeping.
		for ctx.Err() == nil {
			found, err := w.RunOnce(ctx)
			if err != nil {
				log.Printf("jobs: %v", err)
				break
			}
			if !found {
				break
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(pollInterval):
		}
	}
}

// SweepWeather queues a fetch for every workout a weather source should have by now and doesn't; Run does it hourly.
func (w *Worker) SweepWeather(ctx context.Context) {
	if w.Weather == nil {
		return
	}
	if n, err := w.m.EnqueueWeatherDue(ctx, w.Now()); err != nil {
		log.Printf("jobs: could not queue weather fetches: %v", err)
	} else if n > 0 {
		log.Printf("jobs: queued %d weather fetches", n)
	}
}

// RunOnce claims and runs one due job, reporting whether there was one.
// The error is about the queue itself; a job's own failure is recorded on the job.
func (w *Worker) RunOnce(ctx context.Context) (bool, error) {
	// Once claimed, a job runs to completion even if ctx is cancelled for shutdown, rather than sitting "running" until its lease expires.
	ctx = context.WithoutCancel(ctx)
	now := w.Now()
	job, err := w.m.ClaimJob(ctx, now, now.Add(Lease))
	if err != nil {
		return false, fmt.Errorf("claiming a job: %w", err)
	}
	if job == nil {
		return false, nil
	}

	// The wall clock, not w.Now, which tests stand still.
	started := time.Now()
	jobErr := w.runRecovering(ctx, job)
	took := time.Since(started)
	now = w.Now()
	switch {
	case jobErr == nil:
		metrics.Job(job.Kind, "done", took)
		err = w.m.FinishJob(ctx, job.ID, now)
	case permanent(jobErr) || job.Attempts >= MaxAttempts:
		metrics.Job(job.Kind, "dead", took)
		log.Printf("jobs: job %d (%s) is dead after %d attempts: %v", job.ID, job.Kind, job.Attempts, jobErr)
		err = w.m.KillJob(ctx, job.ID, jobErr, now)
	default:
		metrics.Job(job.Kind, "retried", took)
		retryAt := now.Add(baseBackoff << (job.Attempts - 1))
		log.Printf("jobs: job %d (%s) failed, retrying at %v: %v", job.ID, job.Kind, retryAt, jobErr)
		err = w.m.RetryJobLater(ctx, job.ID, retryAt, jobErr, now)
	}
	if err != nil {
		return true, fmt.Errorf("recording the outcome of job %d: %w", job.ID, err)
	}
	return true, nil
}

var errUnknownKind = errors.New("unknown job kind")

// maxPanicFrames is how much of a panic's stack goes into the job's last_error.
const maxPanicFrames = 8

// PanicError is a job handler's panic, turned into an ordinary failure so one bad input can't take the server down.
type PanicError struct {
	Value any
	Stack string
}

func (e *PanicError) Error() string {
	return fmt.Sprintf("panic: %v\n%s", e.Value, e.Stack)
}

// runRecovering runs the job, turning a panic into a *PanicError.
func (w *Worker) runRecovering(ctx context.Context, job *models.Job) (err error) {
	defer func() {
		if v := recover(); v != nil {
			err = &PanicError{Value: v, Stack: panicStack()}
		}
	}()
	return w.run(ctx, job)
}

// panicStack is the stack from the panic site to the handler call, without the runtime's own frames.
func panicStack() string {
	pcs := make([]uintptr, 64)
	// Skips runtime.Callers, panicStack and the deferred func.
	frames := runtime.CallersFrames(pcs[:runtime.Callers(3, pcs)])
	var b strings.Builder
	for n := 0; n < maxPanicFrames; {
		f, more := frames.Next()
		if strings.HasSuffix(f.Function, ".(*Worker).runRecovering") {
			break
		}
		if !strings.HasPrefix(f.Function, "runtime.") {
			fmt.Fprintf(&b, "  %s (%s:%d)\n", f.Function, f.File, f.Line)
			n++
		}
		if !more {
			break
		}
	}
	return strings.TrimSuffix(b.String(), "\n")
}

func (w *Worker) run(ctx context.Context, job *models.Job) error {
	// Jobs act for their owner, so every query stays scoped to that user.
	user := &tokens.UserToken{ID: job.UserID}
	switch job.Kind {
	case models.JobProcessWorkout:
		if job.WorkoutID == nil {
			return fmt.Errorf("%w: %s job without a workout", errUnknownKind, job.Kind)
		}
		if _, err := w.m.ReprocessWorkout(ctx, *job.WorkoutID, user, w.fileRepo); err != nil {
			return err
		}
		if w.Weather != nil {
			// A reprocessed workout whose start moved needs a fresh look; one that has its weather costs no request.
			if err := w.m.EnqueueFetchWeather(ctx, *job.WorkoutID, w.Now(), user); err != nil {
				return err
			}
		}
		// Queued behind any reprocessing still due, so a bulk reprocess regroups routes once at the end.
		return w.m.EnqueueDetectRoutes(ctx, w.Now(), user)
	case models.JobFetchWeather:
		if job.WorkoutID == nil {
			return fmt.Errorf("%w: %s job without a workout", errUnknownKind, job.Kind)
		}
		if w.Weather == nil {
			return nil
		}
		if paused, err := w.accountPaused(ctx, job); paused || err != nil {
			return err
		}
		return w.m.FetchWeather(ctx, *job.WorkoutID, w.Weather, w.Now(), user)
	case models.JobSyncSource:
		if w.Sources == nil {
			return nil
		}
		if paused, err := w.accountPaused(ctx, job); paused || err != nil {
			return err
		}
		_, err := w.Sources.Sync(ctx, w.fileRepo, user)
		return err
	case models.JobDetectRoutes:
		if err := w.m.DetectDuplicates(ctx, w.Now(), user); err != nil {
			return err
		}
		return w.m.DetectRoutes(ctx, user)
	default:
		return fmt.Errorf("%w: %q", errUnknownKind, job.Kind)
	}
}

// accountPaused says the job's account was disabled after ClaimJob picked the job up, so a job that would call out finishes without calling.
// It isn't retried: that would spend its attempts and end dead, and the sweeps queue a fresh one once the account is enabled.
func (w *Worker) accountPaused(ctx context.Context, job *models.Job) (bool, error) {
	err := w.m.AccountEnabled(ctx, job.UserID)
	if errors.Is(err, models.ErrAccountDisabled) {
		log.Printf("jobs: job %d (%s) finished without running: its account was disabled after it was claimed", job.ID, job.Kind)
		return true, nil
	}
	return false, err
}

// permanent errors would fail the same way on every retry.
func permanent(err error) bool {
	return models.IsNotFound(err) ||
		errors.Is(err, errUnknownKind) ||
		errors.Is(err, workouts.ErrUnreadableFile) ||
		errors.Is(err, workouts.ErrUnsupportedActivity) ||
		errors.Is(err, models.ErrNoFileContent) ||
		errors.Is(err, models.ErrNoActivityFile)
}

// SweepSources queues a sync for every connected source; Run does it hourly.
func (w *Worker) SweepSources(ctx context.Context) {
	if w.Sources == nil {
		return
	}
	if n, err := w.m.EnqueueSourceSyncsDue(ctx, w.Now()); err != nil {
		log.Printf("jobs: could not queue source syncs: %v", err)
	} else if n > 0 {
		log.Printf("jobs: queued %d source syncs", n)
	}
}
