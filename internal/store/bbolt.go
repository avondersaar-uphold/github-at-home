//go:build localdev

// bbolt-backed Store. Tier 0 / offline use only. Built only with the
// `localdev` tag; production binaries omit this file entirely so the bbolt
// dependency cannot ship by accident.

package store

import (
	"encoding/json"
	"fmt"
	"time"

	bolt "go.etcd.io/bbolt"
)

var (
	bucketJobs       = []byte("jobs")
	bucketRunners    = []byte("runners")
	bucketLogs       = []byte("logs")
	bucketRepos      = []byte("repos")
	bucketK8sJobs    = []byte("k8sjobs")
	bucketRuns       = []byte("runs")
	bucketUsers      = []byte("users")
	bucketPushEvents = []byte("pushevents")
)

type Store struct {
	db *bolt.DB
}

func New(path string) (*Store, error) {
	db, err := bolt.Open(path, 0o600, &bolt.Options{Timeout: 5 * time.Second})
	if err != nil {
		return nil, fmt.Errorf("open bolt db: %w", err)
	}

	err = db.Update(func(tx *bolt.Tx) error {
		for _, b := range [][]byte{bucketJobs, bucketRunners, bucketLogs, bucketRepos, bucketK8sJobs, bucketRuns, bucketUsers, bucketPushEvents} {
			if _, err := tx.CreateBucketIfNotExists(b); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		db.Close()
		return nil, fmt.Errorf("create buckets: %w", err)
	}

	return &Store{db: db}, nil
}

func (s *Store) Close() error {
	return s.db.Close()
}

// Job operations

func (s *Store) SaveJob(job *Job) error {
	return s.db.Update(func(tx *bolt.Tx) error {
		data, err := json.Marshal(job)
		if err != nil {
			return err
		}
		return tx.Bucket(bucketJobs).Put([]byte(job.ID), data)
	})
}

func (s *Store) GetJob(id string) (*Job, error) {
	var job Job
	err := s.db.View(func(tx *bolt.Tx) error {
		data := tx.Bucket(bucketJobs).Get([]byte(id))
		if data == nil {
			return fmt.Errorf("job not found: %s", id)
		}
		return json.Unmarshal(data, &job)
	})
	if err != nil {
		return nil, err
	}
	return &job, nil
}

func (s *Store) ListJobs(filter func(*Job) bool) ([]*Job, error) {
	var jobs []*Job
	err := s.db.View(func(tx *bolt.Tx) error {
		return tx.Bucket(bucketJobs).ForEach(func(k, v []byte) error {
			var job Job
			if err := json.Unmarshal(v, &job); err != nil {
				return err
			}
			if filter == nil || filter(&job) {
				jobs = append(jobs, &job)
			}
			return nil
		})
	})
	return jobs, err
}

// ClaimQueuedJob scans for the oldest queued job and flips it to assigned in
// one bbolt Update transaction. localdev is single-process, so there's no
// contention to worry about — the Aurora impl is the one that has to be
// careful about concurrent claimers.
func (s *Store) ClaimQueuedJob() (*Job, error) {
	var claimed *Job
	err := s.db.Update(func(tx *bolt.Tx) error {
		bucket := tx.Bucket(bucketJobs)

		var oldestKey []byte
		var oldest *Job
		if err := bucket.ForEach(func(k, v []byte) error {
			var j Job
			if err := json.Unmarshal(v, &j); err != nil {
				return err
			}
			if j.Status != JobStatusQueued {
				return nil
			}
			if oldest == nil || j.CreatedAt.Before(oldest.CreatedAt) {
				kCopy := make([]byte, len(k))
				copy(kCopy, k)
				oldestKey = kCopy
				oldest = &j
			}
			return nil
		}); err != nil {
			return err
		}
		if oldest == nil {
			return nil
		}

		oldest.Status = JobStatusAssigned
		data, err := json.Marshal(oldest)
		if err != nil {
			return err
		}
		if err := bucket.Put(oldestKey, data); err != nil {
			return err
		}
		claimed = oldest
		return nil
	})
	if err != nil {
		return nil, err
	}
	return claimed, nil
}

// UnblockStage flips every blocked job at (run_id, stage_index) to queued.
func (s *Store) UnblockStage(runID string, stageIndex int) error {
	return s.db.Update(func(tx *bolt.Tx) error {
		bucket := tx.Bucket(bucketJobs)
		type pending struct {
			key []byte
			job *Job
		}
		var toFlip []pending
		if err := bucket.ForEach(func(k, v []byte) error {
			var j Job
			if err := json.Unmarshal(v, &j); err != nil {
				return err
			}
			if j.Status == JobStatusBlocked && j.RunID == runID && j.StageIndex == stageIndex {
				kCopy := make([]byte, len(k))
				copy(kCopy, k)
				toFlip = append(toFlip, pending{key: kCopy, job: &j})
			}
			return nil
		}); err != nil {
			return err
		}
		for _, p := range toFlip {
			p.job.Status = JobStatusQueued
			data, err := json.Marshal(p.job)
			if err != nil {
				return err
			}
			if err := bucket.Put(p.key, data); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *Store) UpdateJobStatus(id string, status JobStatus) error {
	return s.db.Update(func(tx *bolt.Tx) error {
		data := tx.Bucket(bucketJobs).Get([]byte(id))
		if data == nil {
			return fmt.Errorf("job not found: %s", id)
		}
		var job Job
		if err := json.Unmarshal(data, &job); err != nil {
			return err
		}
		job.Status = status
		if status == JobStatusRunning {
			job.StartedAt = time.Now()
		}
		if status.IsTerminal() {
			job.CompletedAt = time.Now()
		}
		updated, err := json.Marshal(&job)
		if err != nil {
			return err
		}
		return tx.Bucket(bucketJobs).Put([]byte(id), updated)
	})
}

// Runner operations

func (s *Store) SaveRunner(runner *RunnerInfo) error {
	return s.db.Update(func(tx *bolt.Tx) error {
		data, err := json.Marshal(runner)
		if err != nil {
			return err
		}
		return tx.Bucket(bucketRunners).Put([]byte(runner.ID), data)
	})
}

func (s *Store) GetRunner(id string) (*RunnerInfo, error) {
	var runner RunnerInfo
	err := s.db.View(func(tx *bolt.Tx) error {
		data := tx.Bucket(bucketRunners).Get([]byte(id))
		if data == nil {
			return fmt.Errorf("runner not found: %s", id)
		}
		return json.Unmarshal(data, &runner)
	})
	if err != nil {
		return nil, err
	}
	return &runner, nil
}

func (s *Store) ListRunners() ([]*RunnerInfo, error) {
	var runners []*RunnerInfo
	err := s.db.View(func(tx *bolt.Tx) error {
		return tx.Bucket(bucketRunners).ForEach(func(k, v []byte) error {
			var runner RunnerInfo
			if err := json.Unmarshal(v, &runner); err != nil {
				return err
			}
			runners = append(runners, &runner)
			return nil
		})
	})
	return runners, err
}

// TouchRunnerHeartbeat updates LastHeartbeat to now() and Online=true. Loads
// the existing record and rewrites — the bbolt path is single-process so the
// extra round-trip versus a partial update is irrelevant.
func (s *Store) TouchRunnerHeartbeat(runnerID string) error {
	return s.db.Update(func(tx *bolt.Tx) error {
		bucket := tx.Bucket(bucketRunners)
		data := bucket.Get([]byte(runnerID))
		if data == nil {
			return fmt.Errorf("runner not found: %s", runnerID)
		}
		var r RunnerInfo
		if err := json.Unmarshal(data, &r); err != nil {
			return err
		}
		r.LastHeartbeat = time.Now()
		r.Online = true
		updated, err := json.Marshal(&r)
		if err != nil {
			return err
		}
		return bucket.Put([]byte(runnerID), updated)
	})
}

// Log operations

func (s *Store) AppendLog(entry *LogEntry) error {
	return s.db.Update(func(tx *bolt.Tx) error {
		logBucket := tx.Bucket(bucketLogs)
		jobBucket, err := logBucket.CreateBucketIfNotExists([]byte(entry.JobID))
		if err != nil {
			return err
		}
		key := fmt.Sprintf("%010d", entry.LineNumber)
		data, err := json.Marshal(entry)
		if err != nil {
			return err
		}
		return jobBucket.Put([]byte(key), data)
	})
}

func (s *Store) GetJobLogs(jobID string) ([]*LogEntry, error) {
	var entries []*LogEntry
	err := s.db.View(func(tx *bolt.Tx) error {
		logBucket := tx.Bucket(bucketLogs)
		jobBucket := logBucket.Bucket([]byte(jobID))
		if jobBucket == nil {
			return nil
		}
		return jobBucket.ForEach(func(k, v []byte) error {
			var entry LogEntry
			if err := json.Unmarshal(v, &entry); err != nil {
				return err
			}
			entries = append(entries, &entry)
			return nil
		})
	})
	return entries, err
}

// Repo operations

func (s *Store) SaveRepo(repo *RepoRecord) error {
	return s.db.Update(func(tx *bolt.Tx) error {
		data, err := json.Marshal(repo)
		if err != nil {
			return err
		}
		return tx.Bucket(bucketRepos).Put([]byte(repo.Name), data)
	})
}

func (s *Store) GetRepo(name string) (*RepoRecord, error) {
	var repo RepoRecord
	err := s.db.View(func(tx *bolt.Tx) error {
		data := tx.Bucket(bucketRepos).Get([]byte(name))
		if data == nil {
			return fmt.Errorf("repo not found: %s", name)
		}
		return json.Unmarshal(data, &repo)
	})
	if err != nil {
		return nil, err
	}
	return &repo, nil
}

func (s *Store) ListRepos() ([]*RepoRecord, error) {
	var repos []*RepoRecord
	err := s.db.View(func(tx *bolt.Tx) error {
		return tx.Bucket(bucketRepos).ForEach(func(k, v []byte) error {
			var repo RepoRecord
			if err := json.Unmarshal(v, &repo); err != nil {
				return err
			}
			repos = append(repos, &repo)
			return nil
		})
	})
	return repos, err
}

// K8s Job operations

func (s *Store) SaveK8sJob(record *K8sJobRecord) error {
	return s.db.Update(func(tx *bolt.Tx) error {
		data, err := json.Marshal(record)
		if err != nil {
			return err
		}
		return tx.Bucket(bucketK8sJobs).Put([]byte(record.JobID), data)
	})
}

func (s *Store) GetK8sJobByJobID(jobID string) (*K8sJobRecord, error) {
	var record K8sJobRecord
	err := s.db.View(func(tx *bolt.Tx) error {
		data := tx.Bucket(bucketK8sJobs).Get([]byte(jobID))
		if data == nil {
			return fmt.Errorf("k8s job not found: %s", jobID)
		}
		return json.Unmarshal(data, &record)
	})
	if err != nil {
		return nil, err
	}
	return &record, nil
}

func (s *Store) UpdateK8sJobPhase(jobID, phase string) error {
	return s.db.Update(func(tx *bolt.Tx) error {
		data := tx.Bucket(bucketK8sJobs).Get([]byte(jobID))
		if data == nil {
			return fmt.Errorf("k8s job not found: %s", jobID)
		}
		var record K8sJobRecord
		if err := json.Unmarshal(data, &record); err != nil {
			return err
		}
		record.Phase = phase
		updated, err := json.Marshal(&record)
		if err != nil {
			return err
		}
		return tx.Bucket(bucketK8sJobs).Put([]byte(jobID), updated)
	})
}

// Run operations

func (s *Store) SaveRun(run *RunRecord) error {
	return s.db.Update(func(tx *bolt.Tx) error {
		data, err := json.Marshal(run)
		if err != nil {
			return err
		}
		return tx.Bucket(bucketRuns).Put([]byte(run.ID), data)
	})
}

func (s *Store) GetRun(id string) (*RunRecord, error) {
	var run RunRecord
	err := s.db.View(func(tx *bolt.Tx) error {
		data := tx.Bucket(bucketRuns).Get([]byte(id))
		if data == nil {
			return fmt.Errorf("run not found: %s", id)
		}
		return json.Unmarshal(data, &run)
	})
	if err != nil {
		return nil, err
	}
	return &run, nil
}

func (s *Store) ListRuns(filter func(*RunRecord) bool) ([]*RunRecord, error) {
	var runs []*RunRecord
	err := s.db.View(func(tx *bolt.Tx) error {
		return tx.Bucket(bucketRuns).ForEach(func(k, v []byte) error {
			var run RunRecord
			if err := json.Unmarshal(v, &run); err != nil {
				return err
			}
			if filter == nil || filter(&run) {
				runs = append(runs, &run)
			}
			return nil
		})
	})
	return runs, err
}

func (s *Store) UpdateRunStatus(id, status string) error {
	return s.db.Update(func(tx *bolt.Tx) error {
		data := tx.Bucket(bucketRuns).Get([]byte(id))
		if data == nil {
			return fmt.Errorf("run not found: %s", id)
		}
		var run RunRecord
		if err := json.Unmarshal(data, &run); err != nil {
			return err
		}
		run.Status = status
		if status == "success" || status == "failure" || status == "hooks_complete" || status == "hooks_failed" {
			run.CompletedAt = time.Now()
		}
		updated, err := json.Marshal(&run)
		if err != nil {
			return err
		}
		return tx.Bucket(bucketRuns).Put([]byte(id), updated)
	})
}

// User operations

func (s *Store) SaveUser(user *User) error {
	return s.db.Update(func(tx *bolt.Tx) error {
		data, err := json.Marshal(user)
		if err != nil {
			return err
		}
		return tx.Bucket(bucketUsers).Put([]byte(user.Name), data)
	})
}

func (s *Store) GetUser(name string) (*User, error) {
	var user User
	err := s.db.View(func(tx *bolt.Tx) error {
		data := tx.Bucket(bucketUsers).Get([]byte(name))
		if data == nil {
			return fmt.Errorf("user not found: %s", name)
		}
		return json.Unmarshal(data, &user)
	})
	if err != nil {
		return nil, err
	}
	return &user, nil
}

func (s *Store) ListUsers() ([]*User, error) {
	var users []*User
	err := s.db.View(func(tx *bolt.Tx) error {
		return tx.Bucket(bucketUsers).ForEach(func(k, v []byte) error {
			var user User
			if err := json.Unmarshal(v, &user); err != nil {
				return err
			}
			users = append(users, &user)
			return nil
		})
	})
	return users, err
}

func (s *Store) DeleteUser(name string) error {
	return s.db.Update(func(tx *bolt.Tx) error {
		return tx.Bucket(bucketUsers).Delete([]byte(name))
	})
}

// Push events (idempotency)

// pushEventKey is the composite primary key for push events. Newlines are
// not legal in git refs, so they're a safe separator.
func pushEventKey(repoName, ref, newSHA string) []byte {
	return []byte(repoName + "\n" + ref + "\n" + newSHA)
}

// RecordPushEvent inserts the (repo, ref, new_sha) tuple and reports whether
// the row was newly created. localdev is single-process, so the bbolt
// Update tx serializes any concurrent calls.
func (s *Store) RecordPushEvent(repoName, ref, newSHA string) (bool, error) {
	var fresh bool
	err := s.db.Update(func(tx *bolt.Tx) error {
		bucket := tx.Bucket(bucketPushEvents)
		key := pushEventKey(repoName, ref, newSHA)
		if bucket.Get(key) != nil {
			return nil
		}
		ts, err := time.Now().MarshalBinary()
		if err != nil {
			return err
		}
		if err := bucket.Put(key, ts); err != nil {
			return err
		}
		fresh = true
		return nil
	})
	return fresh, err
}
