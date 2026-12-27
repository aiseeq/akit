package main

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"math"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/aiseeq/akit/v2/models"
	"github.com/aiseeq/akit/v2/price"
	"github.com/aiseeq/akit/v2/rates"
	"github.com/aiseeq/akit/v2/session"
	"github.com/aiseeq/akit/v2/transcript"
	"github.com/aiseeq/akit/v2/transcript/waitrec"
)

// tally — расход ответов модели: токены и цена по API.
type tally struct {
	replies                            int
	input, cacheWrite, cacheRead, outp int64
	usd                                float64
	pctWeek100                         map[string]float64
	week100Replies                     map[string]int
	noWeek100                          int
	roughWeek                          int // replies counted by a weight not measured well
	unpriced                           int // ответов, у модели или режима которых нет цены
}

type usageReply struct {
	session string
	r       *transcript.Reply
}

func (t *tally) add(model string, u *price.Usage) {
	t.replies++
	t.input += u.Input
	t.cacheWrite += u.CacheWrite
	t.cacheRead += u.CacheRead
	t.outp += u.Output
	if c, ok := price.Cost(model, *u); ok {
		t.usd += c
	} else {
		t.unpriced++
	}
}

// addWeek100 adds a reply to the percent of its provider's $100 week: by the weight of its model, or by the one rate of
// a provider that has no weights.
func (t *tally) addWeek100(model string, usd float64, priced bool, limits *usageLimits) {
	provider := models.Provider(model)
	weight, weighed := limits.weights.Of(provider, model)
	pct := usd * weight.Pct
	if !weighed {
		rate, ok := limits.rates[provider]
		if !ok || provider == "" || !rate.usable() {
			t.noWeek100++
			return
		}
		pct = usd / (rate.apiWeek * 100 / rate.planMonth) * 100
	}
	if !priced {
		return
	}
	if weight.Rough {
		t.roughWeek++
	}
	if t.pctWeek100 == nil {
		t.pctWeek100 = map[string]float64{}
		t.week100Replies = map[string]int{}
	}
	t.pctWeek100[provider] += pct
	t.week100Replies[provider]++
}

func (t *tally) merge(o *tally) {
	t.replies += o.replies
	t.input += o.input
	t.cacheWrite += o.cacheWrite
	t.cacheRead += o.cacheRead
	t.outp += o.outp
	t.usd += o.usd
	for provider, pct := range o.pctWeek100 {
		if t.pctWeek100 == nil {
			t.pctWeek100 = map[string]float64{}
			t.week100Replies = map[string]int{}
		}
		t.pctWeek100[provider] += pct
		t.week100Replies[provider] += o.week100Replies[provider]
	}
	t.noWeek100 += o.noWeek100
	t.roughWeek += o.roughWeek
	t.unpriced += o.unpriced
}

// reportUsage печатает расход отобранных событий: строка на сессию и итог. Ответ модели, разложенный Claude Code
// на несколько записей, считается один раз — по id сообщения, без него — по id запроса; расход растёт к последней
// записи, берётся запись с наибольшим Output.
func reportUsage(res result, sources []source, opts options, e env, w io.Writer) int {
	ratePath := usageRatesPath(e)
	limits := usageLimits{path: ratePath}
	limits.rates, limits.rateErr = readUsageRates(ratePath, e.now)
	limits.weights, limits.weightErr = readUsageWeights(ratePath, e.now)
	replies := usageReplies(res.hits)
	per := map[string]*tally{}
	for _, rp := range replies {
		t := per[rp.session]
		if t == nil {
			t = &tally{}
			per[rp.session] = t
		}
		t.add(rp.r.Model, rp.r.Usage)
		usd, ok := price.Cost(rp.r.Model, *rp.r.Usage)
		t.addWeek100(rp.r.Model, usd, ok, &limits)
	}
	if len(per) == 0 {
		fmt.Fprintf(w, "tl: no model replies with usage in %d transcript(s)%s; %s%s\n", res.files, windowNote(opts, e),
			usageScope(sources, opts, e), res.problems())
		return exitNone
	}
	ids := make([]string, 0, len(per))
	for id := range per {
		ids = append(ids, id)
	}
	providerSet := make(map[string]bool, len(limits.rates))
	for provider := range limits.rates {
		providerSet[provider] = true
	}
	for _, rp := range replies {
		if provider := models.Provider(rp.r.Model); provider != "" {
			providerSet[provider] = true
		}
	}
	providers := slices.Sorted(maps.Keys(providerSet))
	hasPct := slices.ContainsFunc(ids, func(id string) bool { return len(per[id].week100Replies) > 0 })
	slices.SortFunc(ids, func(a, b string) int {
		if hasPct {
			return cmp.Or(cmp.Compare(usageMaxPct(per[b], providers), usageMaxPct(per[a], providers)), cmp.Compare(res.linkIDs[a], res.linkIDs[b]))
		}
		return cmp.Or(cmp.Compare(per[b].usd, per[a].usd), cmp.Compare(res.linkIDs[a], res.linkIDs[b]))
	})
	header := []string{"session", "replies", "input", "cache_write", "cache_read", "output"}
	for _, provider := range providers {
		header = append(header, "pct100_"+provider)
	}
	header = append(header, "usd_api")
	fmt.Fprintln(w, strings.Join(header, "\t"))
	var total tally
	for _, id := range ids {
		t := per[id]
		total.merge(t)
		name := res.linkIDs[id]
		if name == "" {
			name = id
		}
		if n := res.names[id]; n != "" {
			name += " " + n
		}
		fmt.Fprintln(w, usageRow(name, t, providers))
	}
	fmt.Fprintln(w, usageRow("total", &total, providers))
	fmt.Fprintln(w, usageSummary(total, replies, len(ids), &limits, sources, opts, e, res))
	return 0
}

func usageReplies(hits []hit) []usageReply {
	var replies []usageReply
	last := map[string]int{}   // ответ в исходном transcript-файле → индекс в replies
	copies := map[string]int{} // один agent transcript под разными родителями → индекс в replies
	for i := range hits {
		h := &hits[i]
		if u := h.ev.Tokens.PriceUsage(); u != nil {
			r := &transcript.Reply{ID: fmt.Sprintf("codex:%d", h.ev.Line), Model: h.ev.Tokens.Model, Usage: u}
			appendUsageReply(&replies, last, copies, h, r)
			continue
		}
		r := h.ev.Reply
		if r == nil || r.Usage == nil {
			continue
		}
		key := cmp.Or(r.ID, r.RequestID)
		if key == "" {
			replies = append(replies, usageReply{h.src.Path, r})
			continue
		}
		appendUsageReply(&replies, last, copies, h, r)
	}
	return replies
}

func appendUsageReply(replies *[]usageReply, last, copies map[string]int, h *hit, r *transcript.Reply) {
	key := cmp.Or(r.ID, r.RequestID)
	session := cmp.Or(h.src.ParentID, h.src.Path)
	localKey := session + "\x00" + key
	if j, ok := last[localKey]; ok {
		keepLargestReply(*replies, j, r)
		return
	}
	copyKey := copiedAgentReplyKey(h.src.Path, r)
	if copyKey != "" {
		if j, ok := copies[copyKey]; ok {
			last[localKey] = j
			keepLargestReply(*replies, j, r)
			return
		}
		copies[copyKey] = len(*replies)
	}
	last[localKey] = len(*replies)
	*replies = append(*replies, usageReply{h.src.Path, r})
}

func copiedAgentReplyKey(path string, reply *transcript.Reply) string {
	base := filepath.Base(path)
	if !strings.Contains(path, string(filepath.Separator)+"subagents"+string(filepath.Separator)) ||
		!strings.HasPrefix(base, "agent-") || (reply.ID == "" && reply.RequestID == "") {
		return ""
	}
	return base + "\x00" + reply.ID + "\x00" + reply.RequestID
}

func keepLargestReply(replies []usageReply, index int, reply *transcript.Reply) {
	if reply.Usage.Output > replies[index].r.Usage.Output {
		replies[index].r = reply
	}
}

func usageSummary(total tally, replies []usageReply, sessionCount int, limits *usageLimits, sources []source, opts options, e env, res result) string {
	summary := fmt.Sprintf("tl: %d session(s), %d reply(ies); pct100_<provider> — %% of provider $100 subscription week; usd_api — API list price (price table %s); rates: %s",
		sessionCount, total.replies, price.Checked, limits.path)
	if limits.rateErr != nil {
		summary += "; no subscription rates (" + limits.rateErr.Error() + "); configure XDG_CONFIG_HOME/akit/rates.tsv or ~/.config/akit/rates.tsv"
	}
	providers := map[string]bool{}
	for provider := range limits.rates {
		providers[provider] = true
	}
	for _, rp := range replies {
		if provider := models.Provider(rp.r.Model); provider != "" {
			providers[provider] = true
		}
	}
	var used, weighed []string
	for _, provider := range slices.Sorted(maps.Keys(providers)) {
		if measured, ok := limits.weights.Measured(provider); ok {
			weighed = append(weighed, provider+"="+measured.Format(time.DateOnly))
		} else if rate, ok := limits.rates[provider]; ok && !rate.validFrom.IsZero() {
			used = append(used, provider+"="+rate.validFrom.Format(time.DateOnly))
		} else {
			used = append(used, provider+"=missing")
		}
	}
	if len(used) > 0 && limits.rateErr == nil {
		summary += "; valid_from: " + strings.Join(used, ",")
	}
	if len(weighed) > 0 {
		summary += "; by the weight of the model, newest row: " + strings.Join(weighed, ",") + " (" + limits.weights.Path + ")"
		if total.roughWeek > 0 {
			summary += fmt.Sprintf(", %d reply(ies) by a preliminary weight or the one for models not measured", total.roughWeek)
		}
	}
	if limits.weightErr != nil {
		summary += "; " + limits.weightErr.Error() + ", so one rate for all models of a provider"
	}
	var invalidRates strings.Builder
	for _, provider := range slices.Sorted(maps.Keys(limits.rates)) {
		if _, weighed := limits.weights.Measured(provider); weighed {
			continue // its rate is not used
		}
		if rate := limits.rates[provider]; rate.invalid != "" {
			invalidRates.WriteString("; invalid subscription rate: ")
			invalidRates.WriteString(rate.invalid)
		}
	}
	summary += invalidRates.String()
	if total.noWeek100 > 0 {
		summary += fmt.Sprintf("; %d reply(ies) without a subscription rate", total.noWeek100)
	}
	if total.unpriced > 0 {
		summary += fmt.Sprintf("; %d reply(ies) without a price not in usd_api", total.unpriced)
	}
	return summary + "; " + usageScope(sources, opts, e) + res.problems()
}

// usageScope — что прочитано: расход вне этих журналов (запуск `claude -p --no-session-persistence` журнала не
// пишет, у других клиентов он свой) в итог не входит, и читатель итога должен это видеть.
// Расход по token_count в rollout Codex включён в тот же итог, что и ответы Claude.
func usageScope(sources []source, opts options, e env) string {
	var read string
	switch {
	case opts.all:
		read = filepath.Join(session.ProjectsDir(e.home), "*")
		if opts.project != "" {
			read += projectFolder(opts.project) + "*"
		}
		if opts.noSubagents {
			read += " without subagents"
		}
	case len(sources) > 0:
		read = sources[0].Path
		if len(sources) > 1 {
			read += fmt.Sprintf(" and %d subagent transcript(s)", len(sources)-1)
		}
	}
	scope := "read: " + read + "; not counted: runs without a transcript (claude -p --no-session-persistence)"
	if opts.codex || opts.codexExt || slices.ContainsFunc(sources, func(s source) bool { return waitrec.IsRollout(s.Path) }) {
		scope += "; codex rollout token_count included"
	}
	if opts.codexExt {
		scope += " (with rollouts outside worker)"
	}
	return scope
}

func usageRow(name string, t *tally, providers []string) string {
	fields := []string{name, strconv.Itoa(t.replies), strconv.FormatInt(t.input, 10), strconv.FormatInt(t.cacheWrite, 10),
		strconv.FormatInt(t.cacheRead, 10), strconv.FormatInt(t.outp, 10)}
	for _, provider := range providers {
		pct := "-"
		if t.week100Replies[provider] > 0 {
			pct = fmt.Sprintf("%.2f", t.pctWeek100[provider])
		}
		fields = append(fields, pct)
	}
	fields = append(fields, fmt.Sprintf("%.2f", t.usd))
	return strings.Join(fields, "\t")
}

func usageMaxPct(t *tally, providers []string) float64 {
	var max float64
	for _, provider := range providers {
		if pct := t.pctWeek100[provider]; pct > max {
			max = pct
		}
	}
	return max
}

// usageLimits is what turns API prices into parts of a subscription week.
type usageLimits struct {
	path      string // of the rates
	rates     map[string]usageRate
	rateErr   error
	weights   rates.Weights
	weightErr error
}

type usageRate struct {
	apiWeek, planMonth float64
	validFrom          time.Time
	line               int
	invalid            string
}

func (r usageRate) usable() bool {
	return r.invalid == "" && r.apiWeek > 0 && r.planMonth > 0 && !math.IsNaN(r.apiWeek) && !math.IsInf(r.apiWeek, 0) &&
		!math.IsNaN(r.planMonth) && !math.IsInf(r.planMonth, 0)
}

func usageRatesPath(e env) string {
	base := e.configHome
	if base == "" {
		base = filepath.Join(e.home, ".config")
	}
	return filepath.Join(base, "akit", "rates.tsv")
}

// readUsageWeights reads the weights of the models beside the rates. Without the file no provider has any, and the rates
// hold for all.
func readUsageWeights(ratePath string, now time.Time) (rates.Weights, error) {
	weights, err := rates.ReadWeights(rates.WeightsPath(ratePath), now)
	if errors.Is(err, fs.ErrNotExist) {
		return rates.Weights{}, nil
	}
	return weights, err
}

func readUsageRates(path string, now time.Time) (map[string]usageRate, error) {
	table, err := rates.Read(path, now)
	if err != nil {
		return nil, err
	}
	selected := map[string]usageRate{}
	for _, provider := range table.Providers {
		row, ok := table.Latest(provider, "")
		if !ok {
			selected[provider] = usageRate{}
			continue
		}
		var invalid string
		if row.InvalidPlan != nil {
			invalid = row.InvalidPlan.Error()
		} else if row.InvalidWeek != nil {
			invalid = row.InvalidWeek.Error()
		}
		selected[provider] = usageRate{apiWeek: row.APIUSDWeek, planMonth: row.PlanUSDMonth,
			validFrom: row.ValidFrom, line: row.Line, invalid: invalid}
	}
	return selected, nil
}
