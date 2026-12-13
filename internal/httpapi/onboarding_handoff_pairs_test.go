package httpapi

import (
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/ChinaKai/AHA2/internal/store"
)

// handoffPairCase is a guide create's group choice that does not line up
// (bad) next to the legal request it could be mistaken for (legal). The
// group lists are built per fixture, since route IDs differ.
type handoffPairCase struct {
	name  string
	bound []string
	legal func(f *handoffFixture) map[string]any
	bad   func(f *handoffFixture) map[string]any
	// moved: the groups the legal request hands over.
	moved []string
}

func handoffPairCases() []handoffPairCase {
	lists := func(convs, routes []string) map[string]any {
		body := map[string]any{"clone_channel_conversation_ids": convs, "clone_channel_route_ids": routes}
		if convs == nil {
			body["clone_channel_conversation_ids"] = nil
		}
		if routes == nil {
			body["clone_channel_route_ids"] = nil
		}
		return body
	}
	omitted := func(f *handoffFixture) map[string]any {
		return lists([]string{f.group["a"], f.group["b"]}, nil)
	}
	return []handoffPairCase{
		// An explicit choice from a client that sends no route list, against
		// the same groups with blank route IDs.
		{name: "blank routes against omitted routes", bound: []string{"a", "b", "c"}, legal: omitted, moved: []string{"a", "b"},
			bad: func(f *handoffFixture) map[string]any {
				return lists([]string{f.group["a"], f.group["b"]}, []string{"", " "})
			}},
		{name: "empty route list against omitted routes", bound: []string{"a", "b", "c"}, legal: omitted, moved: []string{"a", "b"},
			bad: func(f *handoffFixture) map[string]any {
				return lists([]string{f.group["a"], f.group["b"]}, []string{})
			}},
		{name: "one blank route", bound: []string{"a", "b", "c"}, legal: func(f *handoffFixture) map[string]any { return f.pick("a", "b") }, moved: []string{"a", "b"},
			bad: func(f *handoffFixture) map[string]any {
				return lists([]string{f.group["a"], f.group["b"]}, []string{f.routeOf("a"), ""})
			}},
		// The default choice (the source's only group), against route IDs
		// with no group to pair with.
		{name: "routes without groups against default", bound: []string{"a"}, legal: func(*handoffFixture) map[string]any { return defaultChoice }, moved: []string{"a"},
			bad: func(f *handoffFixture) map[string]any { return lists(nil, []string{f.routeOf("a")}) }},
		{name: "fewer routes than groups", bound: []string{"a", "b", "c"}, legal: func(f *handoffFixture) map[string]any { return f.pick("a", "b") }, moved: []string{"a", "b"},
			bad: func(f *handoffFixture) map[string]any {
				return lists([]string{f.group["a"], f.group["b"]}, []string{f.routeOf("a")})
			}},
		{name: "one group with two routes", bound: []string{"a", "c"}, legal: func(f *handoffFixture) map[string]any { return f.pick("a") }, moved: []string{"a"},
			bad: func(f *handoffFixture) map[string]any {
				return lists([]string{f.group["a"], f.group["a"]}, []string{"channel_route_other", f.routeOf("a")})
			}},
		{name: "route paired with a blank group", bound: []string{"a", "c"}, legal: func(f *handoffFixture) map[string]any { return f.pick("a") }, moved: []string{"a"},
			bad: func(f *handoffFixture) map[string]any {
				return lists([]string{"", f.group["a"]}, []string{f.routeOf("c"), f.routeOf("a")})
			}},
		// A group list with a blank item is not the default choice: the
		// channel service would read the blank item as "the source's only
		// group" (refused while the source holds several), while the
		// operation's key dropped it and matched the legal request.
		{name: "blank group among omitted routes", bound: []string{"a", "b"}, legal: func(f *handoffFixture) map[string]any { return lists([]string{f.group["a"]}, nil) }, moved: []string{"a"},
			bad: func(f *handoffFixture) map[string]any { return lists([]string{f.group["a"], "  "}, nil) }},
		{name: "empty group among omitted routes", bound: []string{"a", "b"}, legal: func(f *handoffFixture) map[string]any { return lists([]string{f.group["a"]}, nil) }, moved: []string{"a"},
			bad: func(f *handoffFixture) map[string]any { return lists([]string{"", f.group["a"]}, nil) }},
		{name: "blank group list against default", bound: []string{"a"}, legal: func(*handoffFixture) map[string]any { return defaultChoice }, moved: []string{"a"},
			bad: func(*handoffFixture) map[string]any { return lists([]string{"  "}, nil) }},
	}
}

// guideInterruptOnce makes the next guide create stop after its Task exists
// and before the handoff and the first message.
func guideInterruptOnce(f *handoffFixture) {
	var once sync.Once
	f.server.onboardingCreates.hook = func(stage string, _ store.OnboardingCreate) {
		if stage == "created" {
			hit := false
			once.Do(func() { hit = true })
			if hit {
				panic(http.ErrAbortHandler)
			}
		}
	}
}

// newestGuideTask is the guide Task made by the interrupted create.
func (f *handoffFixture) newestGuideTask() string {
	f.t.Helper()
	items, err := f.database.ListTaskCloneSources(f.ctx)
	if err != nil {
		f.t.Fatal(err)
	}
	for _, item := range items {
		if item.ID != f.source.ID && item.Title == "接续" {
			return item.ID
		}
	}
	f.t.Fatal("guide Task not found")
	return ""
}

func (f *handoffFixture) refusedAsMismatch(t *testing.T, label string, reply handoffReply) {
	t.Helper()
	if reply.err != nil || reply.status != http.StatusBadRequest || reply.body["error"] != store.ChannelRouteErrorTargetInvalid || reply.body["replayed"] == true {
		t.Fatalf("%s = %d %v %v, want 400 %s", label, reply.status, reply.body, reply.err, store.ChannelRouteErrorTargetInvalid)
	}
}

// A guide create whose group and route lists do not line up is refused
// before anything happens, whether the operation is new, done, or cut off
// after its Task exists and before its first message: the refusal adds no
// Task, message or Turn and moves no group, and the legal request of the
// same operation still makes, replays or resumes its Task exactly once.
func TestOnboardingTaskHandoffRefusesMismatchedPairs(t *testing.T) {
	for _, item := range handoffPairCases() {
		t.Run(item.name+"/first attempt", func(t *testing.T) {
			f := newHandoffFixture(t, item.bound...)
			tasks0, source0 := f.tasks(), f.holds(f.source.ID)
			for attempt := 1; attempt <= 2; attempt++ {
				f.refusedAsMismatch(t, "first attempt", f.create("op_pairs_first", item.bad(f)))
			}
			if f.tasks() != tasks0 || !sameHeld(f.holds(f.source.ID), keys(source0)...) {
				t.Fatalf("refusal made %d Tasks; source holds %v", f.tasks()-tasks0, f.holds(f.source.ID))
			}
			// The refusal did not use up the operation.
			made := f.create("op_pairs_first", item.legal(f))
			if made.status != http.StatusCreated || made.body["start_state"] != "started" || !sameHeld(f.holds(made.taskID()), item.moved...) {
				t.Fatalf("legal create after the refusal = %d %v (holds %v)", made.status, made.body, f.holds(made.taskID()))
			}
			if f.tasks() != tasks0+1 || f.turns(made.taskID()) != 1 || f.ownerMessages(made.taskID()) != 1 {
				t.Fatalf("tasks=%d turns=%d messages=%d", f.tasks()-tasks0, f.turns(made.taskID()), f.ownerMessages(made.taskID()))
			}
		})
		t.Run(item.name+"/after the handoff", func(t *testing.T) {
			f := newHandoffFixture(t, item.bound...)
			tasks0 := f.tasks()
			// Kept as sent: after the handoff the groups' routes belong to the
			// new Task, and the retry repeats the original request.
			legal := item.legal(f)
			made := f.create("op_pairs_done", legal)
			if made.status != http.StatusCreated || !sameHeld(f.holds(made.taskID()), item.moved...) {
				t.Fatalf("legal create = %d %v", made.status, made.body)
			}
			taskID, source := made.taskID(), f.holds(f.source.ID)
			for attempt := 1; attempt <= 2; attempt++ {
				f.refusedAsMismatch(t, "retry after the handoff", f.create("op_pairs_done", item.bad(f)))
			}
			if f.tasks() != tasks0+1 || f.turns(taskID) != 1 || f.ownerMessages(taskID) != 1 || !sameHeld(f.holds(taskID), item.moved...) || !sameHeld(f.holds(f.source.ID), keys(source)...) {
				t.Fatalf("after refusals tasks=%d turns=%d messages=%d Task holds %v source holds %v", f.tasks()-tasks0, f.turns(taskID), f.ownerMessages(taskID), f.holds(taskID), f.holds(f.source.ID))
			}
			// The legal request still finds the original Task.
			again := f.create("op_pairs_done", legal)
			if again.status != http.StatusOK || again.body["replayed"] != true || again.taskID() != taskID || again.body["start_state"] != "started" {
				t.Fatalf("legal retry = %d %v", again.status, again.body)
			}
			if f.turns(taskID) != 1 || f.ownerMessages(taskID) != 1 || !sameHeld(f.holds(taskID), item.moved...) {
				t.Fatalf("after legal retry turns=%d messages=%d holds %v", f.turns(taskID), f.ownerMessages(taskID), f.holds(taskID))
			}
		})
		t.Run(item.name+"/cut before the first message", func(t *testing.T) {
			f := newHandoffFixture(t, item.bound...)
			tasks0, source0 := f.tasks(), f.holds(f.source.ID)
			legal := item.legal(f)
			guideInterruptOnce(f)
			if reply := f.create("op_pairs_cut", legal); reply.err == nil {
				t.Fatalf("interrupted attempt answered %d %v", reply.status, reply.body)
			}
			taskID := f.newestGuideTask()
			if f.tasks() != tasks0+1 || f.turns(taskID) != 0 || f.ownerMessages(taskID) != 0 || len(f.holds(taskID)) != 0 {
				t.Fatalf("interrupted: tasks=%d turns=%d messages=%d holds %v", f.tasks()-tasks0, f.turns(taskID), f.ownerMessages(taskID), f.holds(taskID))
			}
			for attempt := 1; attempt <= 2; attempt++ {
				f.refusedAsMismatch(t, "retry after the cut", f.create("op_pairs_cut", item.bad(f)))
			}
			if f.tasks() != tasks0+1 || f.turns(taskID) != 0 || f.ownerMessages(taskID) != 0 || len(f.holds(taskID)) != 0 || !sameHeld(f.holds(f.source.ID), keys(source0)...) {
				t.Fatalf("after refusals tasks=%d turns=%d messages=%d Task holds %v source holds %v", f.tasks()-tasks0, f.turns(taskID), f.ownerMessages(taskID), f.holds(taskID), f.holds(f.source.ID))
			}
			// The legal request resumes it: one first message, and the cut-off
			// handoff is not done now.
			for attempt := 1; attempt <= 2; attempt++ {
				reply := f.create("op_pairs_cut", legal)
				if reply.status != http.StatusOK || reply.taskID() != taskID || reply.body["start_state"] != "started" || len(reply.warnings()) != 1 {
					t.Fatalf("legal retry %d = %d %v", attempt, reply.status, reply.body)
				}
			}
			if f.tasks() != tasks0+1 || f.turns(taskID) != 1 || f.ownerMessages(taskID) != 1 || len(f.holds(taskID)) != 0 || !sameHeld(f.holds(f.source.ID), keys(source0)...) {
				t.Fatalf("after legal retries tasks=%d turns=%d messages=%d Task holds %v source holds %v", f.tasks()-tasks0, f.turns(taskID), f.ownerMessages(taskID), f.holds(taskID), f.holds(f.source.ID))
			}
		})
	}
}

// The same legal choice written another way is still the same request:
// pairs in another order, a pair repeated, padded IDs, and an empty route
// list for the default choice. (A group list of blank items is no longer
// read as the default choice: see "blank group list against default".) Another choice, and default against
// explicit, are still refused as another request.
func TestOnboardingTaskHandoffEquivalentPairs(t *testing.T) {
	f := newHandoffFixture(t, "a", "b", "c")
	ra, rb := f.routeOf("a"), f.routeOf("b")
	a, b := f.group["a"], f.group["b"]
	made := f.create("op_pairs_same", f.pick("a", "b"))
	if made.status != http.StatusCreated {
		t.Fatalf("create = %d %v", made.status, made.body)
	}
	taskID := made.taskID()
	for name, extra := range map[string]map[string]any{
		"reordered":     {"clone_channel_conversation_ids": []string{b, a}, "clone_channel_route_ids": []string{rb, ra}},
		"pair repeated": {"clone_channel_conversation_ids": []string{a, b, a}, "clone_channel_route_ids": []string{ra, rb, ra}},
		"padded routes": {"clone_channel_conversation_ids": []string{a, b}, "clone_channel_route_ids": []string{" " + ra, rb + " "}},
		"padded groups": {"clone_channel_conversation_ids": []string{" " + a, b + " "}, "clone_channel_route_ids": []string{ra, rb}},
	} {
		if reply := f.create("op_pairs_same", extra); reply.status != http.StatusOK || reply.taskID() != taskID || reply.body["replayed"] != true {
			t.Fatalf("%s = %d %v", name, reply.status, reply.body)
		}
	}
	for name, extra := range map[string]map[string]any{
		"other group":     f.pick("a", "c"),
		"crossed pairs":   {"clone_channel_conversation_ids": []string{a, b}, "clone_channel_route_ids": []string{rb, ra}},
		"routes left out": {"clone_channel_conversation_ids": []string{a, b}, "clone_channel_route_ids": nil},
		"default":         defaultChoice,
	} {
		if reply := f.create("op_pairs_same", extra); reply.status != http.StatusConflict || reply.body["error"] != "onboarding_operation_conflict" || reply.body["object_id"] != taskID {
			t.Fatalf("%s = %d %v", name, reply.status, reply.body)
		}
	}
	if f.turns(taskID) != 1 || f.ownerMessages(taskID) != 1 || !sameHeld(f.holds(taskID), "a", "b") || !sameHeld(f.holds(f.source.ID), "c") {
		t.Fatalf("turns=%d messages=%d Task holds %v source holds %v", f.turns(taskID), f.ownerMessages(taskID), f.holds(taskID), f.holds(f.source.ID))
	}

	// The default choice: an empty route list is the same as none.
	g := newHandoffFixture(t, "a")
	first := g.create("op_pairs_default", defaultChoice)
	if first.status != http.StatusCreated {
		t.Fatalf("default create = %d %v", first.status, first.body)
	}
	if reply := g.create("op_pairs_default", map[string]any{"clone_channel_conversation_ids": []string{}, "clone_channel_route_ids": []string{}}); reply.status != http.StatusOK || reply.taskID() != first.taskID() {
		t.Fatalf("default with empty lists = %d %v", reply.status, reply.body)
	}
	if reply := g.create("op_pairs_default", g.pick("a")); reply.status != http.StatusConflict || reply.body["object_id"] != first.taskID() {
		t.Fatalf("explicit against default = %d %v", reply.status, reply.body)
	}
	if g.turns(first.taskID()) != 1 || g.ownerMessages(first.taskID()) != 1 || !sameHeld(g.holds(first.taskID()), "a") {
		t.Fatalf("default: turns=%d messages=%d holds %v", g.turns(first.taskID()), g.ownerMessages(first.taskID()), g.holds(first.taskID()))
	}
}

func keys(set map[string]bool) []string {
	out := []string{}
	for key := range set {
		out = append(out, key)
	}
	return out
}

// An ordinary create (no guide operation) reads the group and route lists by
// the same rules as a guide create: route IDs with no group, a blank route
// and a blank group item are refused as an invalid choice (a blank route
// used to be answered as a changed binding, and a blank group item as "the
// source's only group"), and nothing is created.
func TestOrdinaryTaskCreateKeepsChannelPairAnswers(t *testing.T) {
	f := newHandoffFixture(t, "a", "b")
	tasks0 := f.tasks()
	for name, extra := range map[string]map[string]any{
		"blank route":           {"clone_channel_conversation_ids": []string{f.group["a"]}, "clone_channel_route_ids": []string{""}},
		"routes without groups": {"clone_channel_conversation_ids": nil, "clone_channel_route_ids": []string{f.routeOf("a")}},
		"blank group item":      {"clone_channel_conversation_ids": []string{f.group["a"], "  "}, "clone_channel_route_ids": nil},
	} {
		extra["onboarding_operation_id"] = nil
		if reply := f.create("", extra); reply.status != http.StatusBadRequest || reply.body["error"] != store.ChannelRouteErrorTargetInvalid {
			t.Fatalf("ordinary %s = %d %v", name, reply.status, reply.body)
		}
	}
	if f.tasks() != tasks0 || !sameHeld(f.holds(f.source.ID), "a", "b") {
		t.Fatalf("tasks=%d source holds %v", f.tasks()-tasks0, f.holds(f.source.ID))
	}
	made := f.create("", map[string]any{"onboarding_operation_id": nil, "clone_channel_conversation_ids": []string{f.group["a"]}, "clone_channel_route_ids": []string{f.routeOf("a")}})
	if made.status != http.StatusCreated || !sameHeld(f.holds(made.taskID()), "a") {
		t.Fatalf("ordinary create = %d %v", made.status, made.body)
	}
}

// staleFixture binds a, b, c to the source and then binds a again, so the
// route the owner picked for a is stale; it returns that stale route.
func staleFixture(t *testing.T) (*handoffFixture, string) {
	f := newHandoffFixture(t, "a", "b", "c")
	stale := f.routeOf("a")
	f.unbindSource("a")
	f.bindSource("a")
	if f.routeOf("a") == stale {
		t.Fatal("rebinding kept the route")
	}
	return f, stale
}

// A group named with spaces, or more than once, is the same group with the
// same pairing: a stale route is refused as a changed binding (nothing is
// created or moved) exactly as for the plain ID, and the current route
// creates the Task and moves the group. The same holds for ordinary and
// guide creates.
func TestTaskCreateHandoffNormalizedPairsKeepRouteCheck(t *testing.T) {
	forms := map[string]func(a string) []string{
		"plain":           func(a string) []string { return []string{a} },
		"padded":          func(a string) []string { return []string{" " + a + " "} },
		"repeated":        func(a string) []string { return []string{a, a} },
		"repeated padded": func(a string) []string { return []string{a, " " + a} },
	}
	for _, mode := range []string{"ordinary", "guide"} {
		op := func(name string) any {
			if mode == "ordinary" {
				return nil
			}
			return "op_norm_" + strings.ReplaceAll(name, " ", "_")
		}
		for name, form := range forms {
			t.Run(mode+"/"+name+"/stale route", func(t *testing.T) {
				f, stale := staleFixture(t)
				convs := form(f.group["a"])
				routes := make([]string, len(convs))
				for index := range routes {
					routes[index] = stale
				}
				tasks0 := f.tasks()
				reply := f.create("", map[string]any{"onboarding_operation_id": op(name + " stale"), "clone_channel_conversation_ids": convs, "clone_channel_route_ids": routes})
				if reply.status != http.StatusConflict || reply.body["error"] != store.ChannelRouteErrorRouteChanged {
					t.Fatalf("stale route = %d %v", reply.status, reply.body)
				}
				if f.tasks() != tasks0 || !sameHeld(f.holds(f.source.ID), "a", "b", "c") {
					t.Fatalf("stale route made %d Tasks; source holds %v", f.tasks()-tasks0, f.holds(f.source.ID))
				}
			})
			t.Run(mode+"/"+name+"/current route", func(t *testing.T) {
				f, _ := staleFixture(t)
				convs := form(f.group["a"])
				routes := make([]string, len(convs))
				for index := range routes {
					routes[index] = f.routeOf("a")
				}
				reply := f.create("", map[string]any{"onboarding_operation_id": op(name + " current"), "clone_channel_conversation_ids": convs, "clone_channel_route_ids": routes})
				if reply.status != http.StatusCreated || !sameHeld(f.holds(reply.taskID()), "a") || !sameHeld(f.holds(f.source.ID), "b", "c") {
					t.Fatalf("current route = %d %v (holds %v)", reply.status, reply.body, f.holds(reply.taskID()))
				}
				if f.turns(reply.taskID()) != 1 || f.ownerMessages(reply.taskID()) != 1 {
					t.Fatalf("turns=%d messages=%d", f.turns(reply.taskID()), f.ownerMessages(reply.taskID()))
				}
			})
		}
		t.Run(mode+"/one group with its stale and current routes", func(t *testing.T) {
			f, stale := staleFixture(t)
			tasks0 := f.tasks()
			reply := f.create("", map[string]any{"onboarding_operation_id": op("mixed"), "clone_channel_conversation_ids": []string{f.group["a"], " " + f.group["a"]}, "clone_channel_route_ids": []string{f.routeOf("a"), stale}})
			if reply.status != http.StatusBadRequest || reply.body["error"] != store.ChannelRouteErrorTargetInvalid || f.tasks() != tasks0 || !sameHeld(f.holds(f.source.ID), "a", "b", "c") {
				t.Fatalf("mixed routes = %d %v (tasks %d)", reply.status, reply.body, f.tasks()-tasks0)
			}
		})
	}
	// A guide operation that made its Task with the current route: the same
	// group with spaces and the stale route is another request (refused
	// without effect), with the route it sent it is the same request,
	// whether the operation finished or was cut before its first message.
	for _, cut := range []bool{false, true} {
		label := map[bool]string{false: "guide/after the handoff", true: "guide/cut before the first message"}[cut]
		t.Run(label, func(t *testing.T) {
			f, stale := staleFixture(t)
			legal := map[string]any{"clone_channel_conversation_ids": []string{f.group["a"]}, "clone_channel_route_ids": []string{f.routeOf("a")}}
			var taskID string
			wantHeld, wantSource := []string{"a"}, []string{"b", "c"}
			if cut {
				guideInterruptOnce(f)
				if reply := f.create("op_norm_done", legal); reply.err == nil {
					t.Fatalf("interrupted attempt answered %d %v", reply.status, reply.body)
				}
				taskID = f.newestGuideTask()
				wantHeld, wantSource = nil, []string{"a", "b", "c"}
			} else {
				made := f.create("op_norm_done", legal)
				if made.status != http.StatusCreated {
					t.Fatalf("legal create = %d %v", made.status, made.body)
				}
				taskID = made.taskID()
			}
			turns0, messages0, tasks0 := f.turns(taskID), f.ownerMessages(taskID), f.tasks()
			padded := []string{" " + f.group["a"] + " "}
			if reply := f.create("op_norm_done", map[string]any{"clone_channel_conversation_ids": padded, "clone_channel_route_ids": []string{stale}}); reply.status != http.StatusConflict || reply.body["error"] != "onboarding_operation_conflict" || reply.body["object_id"] != taskID {
				t.Fatalf("padded stale retry = %d %v", reply.status, reply.body)
			}
			if f.tasks() != tasks0 || f.turns(taskID) != turns0 || f.ownerMessages(taskID) != messages0 || !sameHeld(f.holds(taskID), wantHeld...) || !sameHeld(f.holds(f.source.ID), wantSource...) {
				t.Fatalf("after refusal tasks=%d turns=%d messages=%d Task holds %v source holds %v", f.tasks()-tasks0, f.turns(taskID), f.ownerMessages(taskID), f.holds(taskID), f.holds(f.source.ID))
			}
			sent := map[string]any{"clone_channel_conversation_ids": padded, "clone_channel_route_ids": legal["clone_channel_route_ids"]}
			if reply := f.create("op_norm_done", sent); reply.status != http.StatusOK || reply.taskID() != taskID || reply.body["start_state"] != "started" {
				t.Fatalf("padded legal retry = %d %v", reply.status, reply.body)
			}
			if f.tasks() != tasks0 || f.turns(taskID) != 1 || f.ownerMessages(taskID) != 1 || !sameHeld(f.holds(taskID), wantHeld...) || !sameHeld(f.holds(f.source.ID), wantSource...) {
				t.Fatalf("after legal retry tasks=%d turns=%d messages=%d Task holds %v source holds %v", f.tasks()-tasks0, f.turns(taskID), f.ownerMessages(taskID), f.holds(taskID), f.holds(f.source.ID))
			}
		})
	}
}
