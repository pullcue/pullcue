package records

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/pullcue/pullcue/internal/chat"
	"github.com/pullcue/pullcue/internal/store"
)

// Version identifies one write of a record, as the store gives it. Compare
// versions for equality only.
type Version = store.Version

// Mode is what a channel rule does about one follow-up event.
type Mode string

// The follow-up modes.
const (
	ModeNone          Mode = "none"
	ModeMessage       Mode = "message"
	ModeThread        Mode = "thread"
	ModeThreadChannel Mode = "thread_channel"
	ModeEmoji         Mode = "emoji"
)

// Modes are the follow-up modes, in the order a form lists them.
var Modes = []Mode{ModeNone, ModeMessage, ModeThread, ModeThreadChannel, ModeEmoji}

// CardStyle is how much of a pull request the card in a channel post shows.
type CardStyle string

// The card styles.
const (
	// CardLarge shows the whole description.
	CardLarge CardStyle = "large"
	// CardMedium shows the start of the description.
	CardMedium CardStyle = "medium"
	// CardSmall is closed to its title, and shows the whole description when
	// it is opened.
	CardSmall CardStyle = "small"
)

// CardStyles are the card styles, in the order a form lists them.
var CardStyles = []CardStyle{CardLarge, CardMedium, CardSmall}

// DefaultCardStyle is the style of a rule that names none, as one saved
// before there were styles does.
const DefaultCardStyle = CardMedium

// RuleRepository is a repository a rule names: its ID, which is what matches,
// and its name as it was when the rule was saved, which is what is shown.
type RuleRepository struct {
	ID   RepositoryID `json:"id"`
	Name string       `json:"name"`
}

// RuleTeam is the team a rule names: its ID, which is what matches, and its
// name as org/slug when the rule was saved, which is what is shown.
type RuleTeam struct {
	ID   TeamID `json:"id"`
	Name string `json:"name"`
}

// Ping is who a rule's posts mention: a person or a group, or neither if it
// is zero.
type Ping struct {
	User  chat.User  `json:"user,omitzero"`
	Group chat.Group `json:"group,omitzero"`
}

// Rule is a channel rule: which pull requests to post in a channel, and what
// to do when they are approved, need another review, are merged or are closed.
//
// A rule read with Rule or Rules carries its Version, so a copy that is
// changed and passed to PutRule is written only if the rule has not changed
// since.
type Rule struct {
	// Number identifies the rule. No two rules are ever given the same
	// number, so rules listed in number order are in the order they were
	// added. It is a storage key, not shown to users.
	Number       int
	Repositories []RuleRepository
	// Team is nil for a rule that names no team.
	Team          *RuleTeam
	RequireLabels []string
	ExcludeLabels []string
	// Card is the style of the rule's posts.
	Card CardStyle
	// Ping is who the rule's posts mention. Zero means nobody.
	Ping       Ping
	OnApproval Mode
	// OnReReview is for a pull request whose approval by the rule's team, or
	// as a whole if the rule names none, was given and has to be given again.
	OnReReview Mode
	OnMerge    Mode
	OnClose    Mode
	// Channel is where the rule posts.
	Channel chat.Channel
	// SavedBy and SavedAt say who saved the rule last, and when.
	SavedBy chat.User
	SavedAt time.Time
	Version Version
}

// TeamID is the team the rule names, or zero if it names none.
func (r Rule) TeamID() TeamID {
	if r.Team == nil {
		return 0
	}
	return r.Team.ID
}

// ruleDoc is a rule as stored.
type ruleDoc struct {
	Number        int              `json:"number"`
	Repositories  []RuleRepository `json:"repositories"`
	Team          *RuleTeam        `json:"team,omitempty"`
	RequireLabels []string         `json:"require_labels"`
	ExcludeLabels []string         `json:"exclude_labels"`
	Card          CardStyle        `json:"card_style,omitempty"`
	Ping          Ping             `json:"ping,omitzero"`
	OnApproval    Mode             `json:"notify_on_approval"`
	OnReReview    Mode             `json:"notify_on_re_review,omitempty"`
	OnMerge       Mode             `json:"notify_on_merge"`
	OnClose       Mode             `json:"notify_on_close"`
	ChatChannelID string           `json:"chat_channel_id"`
	SavedByTenant string           `json:"saved_by_chat_tenant_id"`
	SavedByUser   string           `json:"saved_by_chat_user_id"`
	SavedAt       time.Time        `json:"saved_at"`
}

// modeOrNone reads an absent mode as ModeNone.
func modeOrNone(m Mode) Mode {
	if m == "" {
		return ModeNone
	}
	return m
}

// cardOrDefault reads an absent card style as DefaultCardStyle.
func cardOrDefault(c CardStyle) CardStyle {
	if c == "" {
		return DefaultCardStyle
	}
	return c
}

func (r Rule) doc() ruleDoc {
	return ruleDoc{
		Number:        r.Number,
		Repositories:  nonNil(r.Repositories),
		Team:          r.Team,
		RequireLabels: nonNil(r.RequireLabels),
		ExcludeLabels: nonNil(r.ExcludeLabels),
		Card:          cardOrDefault(r.Card),
		Ping:          r.Ping,
		OnApproval:    modeOrNone(r.OnApproval),
		OnReReview:    modeOrNone(r.OnReReview),
		OnMerge:       modeOrNone(r.OnMerge),
		OnClose:       modeOrNone(r.OnClose),
		ChatChannelID: r.Channel.ID,
		SavedByTenant: r.SavedBy.Tenant,
		SavedByUser:   r.SavedBy.ID,
		SavedAt:       r.SavedAt.UTC(),
	}
}

func (d ruleDoc) rule(v Version) Rule {
	return Rule{
		Number:        d.Number,
		Repositories:  nonNil(d.Repositories),
		Team:          d.Team,
		RequireLabels: nonNil(d.RequireLabels),
		ExcludeLabels: nonNil(d.ExcludeLabels),
		Card:          cardOrDefault(d.Card),
		Ping:          d.Ping,
		OnApproval:    modeOrNone(d.OnApproval),
		OnReReview:    modeOrNone(d.OnReReview),
		OnMerge:       modeOrNone(d.OnMerge),
		OnClose:       modeOrNone(d.OnClose),
		Channel:       chat.Channel{ID: d.ChatChannelID},
		SavedBy:       chat.User{Tenant: d.SavedByTenant, ID: d.SavedByUser},
		SavedAt:       d.SavedAt,
		Version:       v,
	}
}

const rulesPrefix = "rules/"

func ruleKey(n int) string { return rulesPrefix + strconv.Itoa(n) }

// checkRule refuses a rule that cannot be stored.
func checkRule(r Rule) error {
	switch {
	case r.Number <= 0:
		return errors.New("a rule needs a number")
	case len(r.Repositories) == 0:
		return errors.New("a rule needs a repository")
	case r.Channel.ID == "":
		return errors.New("a rule needs a channel")
	}
	return nil
}

// readRule decodes a stored rule, checking that its key and its number agree.
func readRule(rec store.Record) (Rule, error) {
	var d ruleDoc
	if err := decode(rec.Key, rec, &d); err != nil {
		return Rule{}, err
	}
	if rec.Key != ruleKey(d.Number) {
		return Rule{}, &DamagedError{Key: rec.Key, Err: fmt.Errorf("it holds the rule %d", d.Number)}
	}
	return d.rule(rec.Version), nil
}

// Rules returns every rule, in number order.
func (db *DB) Rules(ctx context.Context) ([]Rule, error) {
	recs, err := db.s.List(ctx, rulesPrefix)
	if err != nil {
		return nil, err
	}
	out := make([]Rule, 0, len(recs))
	for _, rec := range recs {
		r, err := readRule(rec)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	// Keys sort as text, so rules/10 comes before rules/2.
	slices.SortFunc(out, func(a, b Rule) int { return cmp.Compare(a.Number, b.Number) })
	return out, nil
}

// Rule reads one rule. found is false if there is none with the number.
func (db *DB) Rule(ctx context.Context, n int) (r Rule, found bool, err error) {
	rec, err := db.s.Get(ctx, ruleKey(n))
	if errors.Is(err, store.ErrNotFound) {
		return Rule{}, false, nil
	}
	if err != nil {
		return Rule{}, false, err
	}
	r, err = readRule(rec)
	if err != nil {
		return Rule{}, false, err
	}
	return r, true, nil
}

// ruleCounterKey is the record of the last number given to a rule. It is not
// under rulesPrefix, so listing the rules does not read it.
const ruleCounterKey = "rule_counter"

// ruleCounter is the document of the rule counter.
type ruleCounter struct {
	Last int `json:"last"`
}

// AddRule stores a new rule under a number no rule has had before, and
// returns it as stored. The number comes from the rule counter, which is
// raised first, so a number is never given twice, even after its rule is
// deleted. A crash between raising the counter and storing the rule wastes a
// number. The number and version r carries are ignored.
func (db *DB) AddRule(ctx context.Context, r Rule) (Rule, error) {
	r.Number = 1
	if err := checkRule(r); err != nil {
		return Rule{}, err
	}
	for {
		n, err := db.nextRuleNumber(ctx)
		if err != nil {
			return Rule{}, err
		}
		r.Number = n
		rec, err := record(ruleKey(n), r.doc())
		if err != nil {
			return Rule{}, err
		}
		v, err := db.s.Create(ctx, rec)
		if errors.Is(err, store.ErrExists) {
			// The counter is behind a rule stored without it, such as by a
			// PullCue too old to keep it: take another number.
			continue
		}
		if err != nil {
			return Rule{}, err
		}
		r.Version = v
		return r, nil
	}
}

// nextRuleNumber raises the rule counter by one and returns the number it
// now holds. With no counter, as in a store whose rules were added before
// there was one, it starts after the highest number in use. A write that
// another one got to first is tried again.
func (db *DB) nextRuleNumber(ctx context.Context) (int, error) {
	for {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		rec, err := db.s.Get(ctx, ruleCounterKey)
		if errors.Is(err, store.ErrNotFound) {
			existing, err := db.Rules(ctx)
			if err != nil {
				return 0, err
			}
			c := ruleCounter{Last: 1}
			if len(existing) > 0 {
				c.Last = existing[len(existing)-1].Number + 1
			}
			first, err := record(ruleCounterKey, c)
			if err != nil {
				return 0, err
			}
			_, err = db.s.Create(ctx, first)
			if errors.Is(err, store.ErrExists) {
				continue
			}
			if err != nil {
				return 0, err
			}
			return c.Last, nil
		}
		if err != nil {
			return 0, err
		}
		var c ruleCounter
		if err := decode(ruleCounterKey, rec, &c); err != nil {
			return 0, err
		}
		c.Last++
		next, err := record(ruleCounterKey, c)
		if err != nil {
			return 0, err
		}
		next.Version = rec.Version
		_, err = db.s.Put(ctx, next)
		if errors.Is(err, store.ErrConflict) {
			continue
		}
		if err != nil {
			return 0, err
		}
		return c.Last, nil
	}
}

// PutRule writes a changed rule, read with Rule or Rules, and returns it as
// stored. It returns ErrConflict if the rule has changed or been deleted since
// it was read.
func (db *DB) PutRule(ctx context.Context, r Rule) (Rule, error) {
	if err := checkRule(r); err != nil {
		return Rule{}, err
	}
	if r.Version == "" {
		return Rule{}, errors.New("a rule must be read before it is changed")
	}
	rec, err := record(ruleKey(r.Number), r.doc())
	if err != nil {
		return Rule{}, err
	}
	rec.Version = r.Version
	v, err := db.s.Put(ctx, rec)
	if err != nil {
		return Rule{}, err
	}
	r.Version = v
	return r, nil
}

// DeleteRule removes a rule. Removing a rule that is not there succeeds. The
// rule's number is not given to another rule.
func (db *DB) DeleteRule(ctx context.Context, n int) error {
	return db.s.Delete(ctx, ruleKey(n))
}

// PostState is the state of a pull request that a channel post shows.
type PostState string

// The states a post shows.
const (
	// PostDraft is a draft.
	PostDraft PostState = "draft"
	// PostOpen is a pull request that waits for review.
	PostOpen PostState = "open"
	// PostApproved is an open pull request with every review it needs.
	PostApproved PostState = "approved"
	// PostMerged is a merged pull request.
	PostMerged PostState = "merged"
	// PostClosed is a pull request closed without merging.
	PostClosed PostState = "closed"
	// PostUnknown is a post whose last edit may or may not be what it shows.
	// It is no pull request's state, so the post is edited again.
	PostUnknown PostState = "unknown"
)

// Post is the record of a pull request's original message in a channel: the
// rule that posted it and, once it has gone, the message.
//
// A record returned by ClaimPost, Post or Posts remembers its version and
// expiry, so a copy that is changed and passed to PutPost is a versioned
// write.
type Post struct {
	PR      PRRef
	Channel chat.Channel
	// Rule is the number of the rule that posted.
	Rule int
	// ClaimedAt is when the post was claimed.
	ClaimedAt time.Time
	// Ref is the message posted. It is empty until the message has gone.
	Ref chat.MessageRef
	// Shown is the state the message shows. A post that names none, as one
	// made before posts showed a state does, shows PostOpen.
	Shown PostState
	// Ping is who the message mentions, which a later change of the rule does
	// not change.
	Ping Ping
	// Seq is the Approval.Seq of the rule's team if its approval was needed
	// again when the message was posted, and zero if it was not. The message
	// asks for that review itself.
	Seq int
	// Late is whether the message says that it is late.
	Late bool

	version store.Version
	expires time.Time
}

// postDoc is a channel post as stored.
type postDoc struct {
	Rule      int             `json:"rule"`
	ClaimedAt time.Time       `json:"claimed_at"`
	Ref       chat.MessageRef `json:"message_ref,omitempty"`
	Shown     PostState       `json:"shown,omitempty"`
	Ping      Ping            `json:"ping,omitzero"`
	Seq       int             `json:"approval_seq,omitempty"`
	Late      bool            `json:"late,omitempty"`
}

// postsOf is the prefix of a pull request's channel posts.
func postsOf(pr PRRef) string { return postsPrefix + prPart(pr) + "/" }

func postKey(pr PRRef, c chat.Channel) string { return postsOf(pr) + segment(c.ID) }

// ClaimPost claims a pull request's original message in a channel before it
// is posted. claimed is false if it was claimed already, which means it has
// been posted or is being posted. The record may be removed after expires;
// zero means never.
func (db *DB) ClaimPost(ctx context.Context, pr PRRef, c chat.Channel, rule int, at, expires time.Time) (p Post, claimed bool, err error) {
	if c.ID == "" {
		return Post{}, false, errors.New("a channel post needs a channel")
	}
	p = Post{PR: pr, Channel: c, Rule: rule, ClaimedAt: at.UTC(), expires: expires}
	rec, err := record(postKey(pr, c), postDoc{Rule: rule, ClaimedAt: p.ClaimedAt})
	if err != nil {
		return Post{}, false, err
	}
	rec.Expires = expires
	v, err := db.s.Create(ctx, rec)
	if errors.Is(err, store.ErrExists) {
		return Post{}, false, nil
	}
	if err != nil {
		return Post{}, false, err
	}
	p.version = v
	return p, true, nil
}

// ReleasePost gives up a claim on a channel post, so that it can be posted
// later.
func (db *DB) ReleasePost(ctx context.Context, pr PRRef, c chat.Channel) error {
	return db.s.Delete(ctx, postKey(pr, c))
}

// Post reads a pull request's post in a channel. found is false if it has not
// been claimed.
func (db *DB) Post(ctx context.Context, pr PRRef, c chat.Channel) (p Post, found bool, err error) {
	key := postKey(pr, c)
	rec, err := db.s.Get(ctx, key)
	if errors.Is(err, store.ErrNotFound) {
		return Post{}, false, nil
	}
	if err != nil {
		return Post{}, false, err
	}
	p, err = readPost(pr, rec)
	if err != nil {
		return Post{}, false, err
	}
	return p, true, nil
}

// Posts returns a pull request's posts in every channel, in key order.
func (db *DB) Posts(ctx context.Context, pr PRRef) ([]Post, error) {
	recs, err := db.s.List(ctx, postsOf(pr))
	if err != nil {
		return nil, err
	}
	out := make([]Post, 0, len(recs))
	for _, rec := range recs {
		p, err := readPost(pr, rec)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, nil
}

func readPost(pr PRRef, rec store.Record) (Post, error) {
	var d postDoc
	if err := decode(rec.Key, rec, &d); err != nil {
		return Post{}, err
	}
	id, err := unescape(strings.TrimPrefix(rec.Key, postsOf(pr)))
	if err != nil {
		return Post{}, fmt.Errorf("the channel post %q names no channel: %w", rec.Key, err)
	}
	shown := d.Shown
	if shown == "" {
		shown = PostOpen
	}
	return Post{
		PR:        pr,
		Channel:   chat.Channel{ID: id},
		Rule:      d.Rule,
		ClaimedAt: d.ClaimedAt,
		Ref:       d.Ref,
		Shown:     shown,
		Ping:      d.Ping,
		Seq:       d.Seq,
		Late:      d.Late,
		version:   rec.Version,
		expires:   rec.Expires,
	}, nil
}

// PutPost writes a claimed post's record back, with the message posted, the
// state it shows, who it mentions, which review it asks for and whether it says
// that it is late. It returns ErrConflict if the record changed or went since it
// was read.
func (db *DB) PutPost(ctx context.Context, p Post) (Post, error) {
	if p.version == "" {
		return Post{}, errors.New("a channel post must be claimed or read before it is written")
	}
	rec, err := record(postKey(p.PR, p.Channel), postDoc{Rule: p.Rule, ClaimedAt: p.ClaimedAt.UTC(), Ref: p.Ref, Shown: p.Shown, Ping: p.Ping, Seq: p.Seq, Late: p.Late})
	if err != nil {
		return Post{}, err
	}
	rec.Version, rec.Expires = p.version, p.expires
	v, err := db.s.Put(ctx, rec)
	if err != nil {
		return Post{}, err
	}
	p.version = v
	return p, nil
}
