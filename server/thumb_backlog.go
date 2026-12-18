package main

import (
	"errors"
	"sync"
	"sync/atomic"
	"time"
)

// Thumbnails made later, while no cover-thumb requests are coming in, so
// that they come from the cache when they're asked for without making anyone
// wait now:
//   - those whose request was cancelled (the cover scrolled away);
//   - those known to be coming (warmThumbs): what a Discover row shows next,
//     on the next visit or the next click (a tag row's next strip, the rest
//     of the Shuffle page being walked, Recommended's next page, books just
//     added to Recently added). Not the whole library: that's
//     -build-thumbnails (thumb_build.go);
//   - a 2x thumbnail a high-density screen asked for before it was made
//     (coverThumbHandler sends the 1x meanwhile).
//
// Warming makes the 1x, and the 2x too while high-density screens are
// using this server (thumb2xWanted).

const (
	backlogSize      = 1024            // cancelled thumbnails remembered; more are dropped
	backlogIdleAfter = 2 * time.Second // quiet time before the backlog runs
	// thumb2xWarmFor: after a 2x thumbnail was last asked for, warming
	// keeps making 2x ones for this long.
	thumb2xWarmFor = 30 * 24 * time.Hour
)

// thumbJob is one thumbnail for the backlog to make.
type thumbJob struct {
	uuid string
	size thumbSize
}

var (
	thumbBacklog = make(chan thumbJob, backlogSize)
	backlogged   sync.Map // thumbJob -> struct{}: in thumbBacklog

	lastThumb2x atomic.Int64 // unix nanoseconds: a 2x thumbnail was last asked for

	backlogRunning  atomic.Bool  // runThumbBacklog is making them: warmThumbs queues
	thumbRequests   atomic.Int64 // cover-thumb requests in progress
	lastThumbFinish atomic.Int64 // unix nanoseconds
)

var errThumbsBusy = errors.New("cover-thumb requests waiting")

// thumbRequestStarted counts a cover-thumb request; call the result when it ends.
func thumbRequestStarted() func() {
	thumbRequests.Add(1)
	return func() {
		lastThumbFinish.Store(time.Now().UnixNano())
		thumbRequests.Add(-1)
	}
}

func thumbsIdle() bool {
	return thumbRequests.Load() == 0 && time.Since(time.Unix(0, lastThumbFinish.Load())) >= backlogIdleAfter
}

// backlogThumb queues a book's thumbnail at size for the backlog (once;
// dropped when the backlog is full).
func backlogThumb(uuid string, size thumbSize) {
	job := thumbJob{uuid, size}
	if _, queued := backlogged.LoadOrStore(job, struct{}{}); queued {
		return
	}
	select {
	case thumbBacklog <- job:
	default:
		backlogged.Delete(job)
	}
}

// thumb2xWanted: a high-density screen asked for a 2x thumbnail lately
// (thumb2xWarmFor), so warming makes those too. Not kept across restarts:
// the first 2x request after one turns it back on.
func thumb2xWanted() bool {
	last := lastThumb2x.Load()
	return last != 0 && time.Since(time.Unix(0, last)) < thumb2xWarmFor
}

// warmThumbs queues the thumbnails of books about to be shown (see the top),
// leaving out those with nothing to make: in the cache already (a stat), or
// known to have no cover. Books the backlog already has cost nothing.
func warmThumbs(uuids ...string) {
	if !backlogRunning.Load() {
		return // nothing would make them (tests, -build-thumbnails)
	}
	sizes := []thumbSize{thumb1x}
	if thumb2xWanted() {
		sizes = append(sizes, thumb2x)
	}
	for _, u := range uuids {
		if u == "" {
			continue
		}
		if _, missing := noCover.Load(u); missing {
			continue
		}
		for _, size := range sizes {
			if _, queued := backlogged.Load(thumbJob{u, size}); queued {
				continue
			}
			if !thumbCached(u, size) {
				backlogThumb(u, size)
			}
		}
	}
}

// runThumbBacklog makes backlogged thumbnails one at a time while the server
// is idle. A cover-thumb request arriving meanwhile stops the current one,
// which goes back in the queue.
func runThumbBacklog() {
	backlogRunning.Store(true)
	yield := func() error {
		if thumbRequests.Load() > 0 {
			return errThumbsBusy
		}
		return nil
	}
	for job := range thumbBacklog {
		backlogged.Delete(job)
		for !thumbsIdle() {
			time.Sleep(backlogIdleAfter / 4)
		}
		imageSem <- struct{}{}
		_, _, err := loadThumb(job.uuid, job.size, yield)
		<-imageSem
		if errors.Is(err, errThumbsBusy) {
			backlogThumb(job.uuid, job.size)
		}
	}
}
