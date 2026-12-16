package slack

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/kazuph/ikesu/internal/api"
)

const (
	reactionRetries       = 3
	reactionRetryInterval = 200 * time.Millisecond
	reactionRepairLimit   = 2
	reactionRepairSpacing = time.Second
)

type postReactionJob struct {
	entry  *slackEntry
	cancel context.CancelFunc
	done   chan struct{}
}

func (d *Daemon) schedulePostReactions(e *slackEntry) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.stopped || e.Resolved || e.MachineDown || !d.ownsPostLocked(e.Key, e.Post) || e.Post.TS == "" {
		return
	}
	post := *e.Post
	prev := d.reactionJobs[post]
	if prev != nil && prev.entry == e {
		return
	}
	dec, machineID := e.Decision, e.MachineID
	ctx, cancel := context.WithCancel(d.ctxOrBgLocked())
	job := &postReactionJob{entry: e, cancel: cancel, done: make(chan struct{})}
	d.reactionJobs[post] = job
	if prev != nil {
		prev.cancel()
	}

	d.wg.Add(1)
	go func() {
		defer d.wg.Done()
		defer func() {
			cancel()
			d.mu.Lock()
			if d.reactionJobs[post] == job {
				delete(d.reactionJobs, post)
			}
			close(job.done)
			d.mu.Unlock()
		}()
		// A reused post may still have an API request unwinding from its old owner.
		if prev != nil {
			<-prev.done
		}
		if ctx.Err() != nil {
			return
		}
		if names := d.initialReactions(machineID, dec); len(names) > 0 {
			d.setPostReactions(ctx, post.TS, names)
		}
	}()
}

func (d *Daemon) initialReactions(machineID string, dec api.Decision) []string {
	limit := min(len(dec.Options), len(NumberEmojis))
	emojis := make([]string, 0, limit+1)
	emojis = append(emojis, NumberEmojis[:limit]...)
	if !d.cfg.AttachLocalMedia && len(dec.Attachments) == 0 && machineID == "local" && dec.Body != nil && len(AttachableMedia(*dec.Body)) > 0 {
		emojis = append(emojis, AttachLocalMediaEmoji)
	}
	return emojis
}

func (d *Daemon) cancelPostReactionsLocked(e *slackEntry) {
	if e.Post != nil {
		if job := d.reactionJobs[*e.Post]; job != nil && job.entry == e {
			job.cancel()
		}
	}
}

func (d *Daemon) waitForReaction(ctx context.Context, delay time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	ready := make(chan struct{})
	timer := d.clock.AfterFunc(delay, func() { close(ready) })
	defer timer.Stop()
	select {
	case <-ready:
	case <-ctx.Done():
	}
	return ctx.Err()
}

func (d *Daemon) retryReaction(ctx context.Context, alreadyDoneCode string, call func() error) error {
	for attempt := 0; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := call()
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		if err == nil {
			return nil
		}
		delay := reactionRetryInterval
		transient := IsTransportError(err)
		var apiErr *APIError
		if errors.As(err, &apiErr) {
			switch apiErr.Code {
			case "ratelimited", "rate_limited":
				transient = true
				delay = apiErr.RetryAfter
			case "internal_error", "service_unavailable", "request_timeout":
				transient = true
			default:
				if alreadyDoneCode != "" && apiErr.Code == alreadyDoneCode {
					return nil
				}
			}
		}
		if !transient || attempt >= reactionRetries {
			return err
		}
		if err := d.waitForReaction(ctx, delay); err != nil {
			return err
		}
	}
}

func (d *Daemon) addPostReactions(ctx context.Context, ts string, names []string, spacing time.Duration) error {
	for _, name := range names {
		if spacing > 0 {
			if err := d.waitForReaction(ctx, spacing); err != nil {
				return err
			}
		}
		if err := d.retryReaction(ctx, "already_reacted", func() error {
			return d.slack.AddReaction(ctx, ts, name)
		}); err != nil {
			return fmt.Errorf(":%s: %w", name, err)
		}
	}
	return nil
}

func (d *Daemon) setPostReactions(ctx context.Context, ts string, names []string) {
	if err := d.addPostReactions(ctx, ts, names, 0); err != nil {
		if ctx.Err() == nil {
			d.log(fmt.Sprintf("Slack リアクションの追加に失敗 (%s): %v", ts, err))
		}
		return
	}
	if err := d.repairPostReactions(ctx, ts, names); err != nil && ctx.Err() == nil {
		d.log(fmt.Sprintf("Slack リアクションの並びを修正できません (%s): %v", ts, err))
	}
}

func (d *Daemon) repairPostReactions(ctx context.Context, ts string, names []string) error {
	for repairs := 0; ; repairs++ {
		var reactions []SlackReaction
		if err := d.retryReaction(ctx, "", func() error {
			var err error
			reactions, err = d.slack.MessageReactions(ctx, ts)
			return err
		}); err != nil {
			return fmt.Errorf("並びの取得に失敗: %w", err)
		}

		// Keep the longest prefix that appears in order. An early :two: can
		// move to the end while the existing :one: stays in place.
		prefix := 0
		byName := make(map[string]SlackReaction, len(reactions))
		for _, reaction := range reactions {
			byName[reaction.Name] = reaction
			if prefix < len(names) && reaction.Name == names[prefix] {
				prefix++
			}
		}
		if prefix == len(names) {
			return nil
		}
		if repairs == reactionRepairLimit {
			return errors.New("付け直しの上限に到達")
		}
		suffix := names[prefix:]
		// Slack can omit users from the list. Count includes every reactor.
		for _, name := range suffix {
			if r, exists := byName[name]; exists && (d.botUserID == "" || r.Count != 1 || len(r.Users) != 1 || r.Users[0] != d.botUserID) {
				return fmt.Errorf(":%s: がボットだけのリアクションと確認できません", name)
			}
		}
		// Remove higher numbers first so a failure leaves the longest usable prefix.
		for i := len(suffix) - 1; i >= 0; i-- {
			name := suffix[i]
			if _, exists := byName[name]; !exists {
				continue
			}
			if err := d.retryReaction(ctx, "no_reaction", func() error {
				return d.slack.RemoveReaction(ctx, ts, name)
			}); err != nil {
				return fmt.Errorf(":%s: の削除に失敗: %w", name, err)
			}
		}
		if err := d.addPostReactions(ctx, ts, suffix, reactionRepairSpacing); err != nil {
			return fmt.Errorf("付け直しに失敗: %w", err)
		}
	}
}
