package valkey

import (
	"slices"
	"strings"

	"github.com/techorionai/constellation-platform-go/streams"
)

// consumerCommands is the command list of a consumer selector.
const consumerCommands = "+xreadgroup +xack +xautoclaim +xpending +xinfo|groups +xinfo|stream " +
	"+xinfo|consumers +xgroup|create +xgroup|createconsumer +xgroup|delconsumer +xrange"

// readerCommands is the command list of a reader selector.
const readerCommands = "+xrange +xinfo|stream"

type streamAccess struct {
	consume    []string
	consumeAll bool
	read       []string
}

// StreamAccess is an option of [ACLSelectors]. It gives a service access to
// the event streams of other services.
type StreamAccess func(*streamAccess)

// ConsumeStreams gives consumer group commands on the streams of the given
// apps. Use it for a service that consumes event streams.
//
// ConsumeStreams panics if an app does not match the app name pattern of
// [streams.GroupName].
func ConsumeStreams(apps ...string) StreamAccess {
	for _, a := range apps {
		mustApp(a)
	}
	apps = slices.Clone(apps)
	return func(o *streamAccess) { o.consume = append(o.consume, apps...) }
}

// ConsumeAllStreams gives consumer group commands on all event streams
// (events.stream:*). Only the events service needs it, because it consumes the
// stream of each registered app.
func ConsumeAllStreams() StreamAccess {
	return func(o *streamAccess) { o.consumeAll = true }
}

// ReadStreams gives only XRANGE and XINFO STREAM, with read-only key access, on
// the streams of the given apps. The revocation listener needs
// ReadStreams("identity"). XINFO STREAM also permits the FULL form, which shows
// group names, consumer names, and pending entry IDs. The ACL cannot limit
// this argument. With [ConsumeAllStreams], ReadStreams adds no reader
// selector, because the consumer selector covers all streams.
//
// ReadStreams panics if an app does not match the app name pattern of
// [streams.GroupName].
func ReadStreams(apps ...string) StreamAccess {
	for _, a := range apps {
		mustApp(a)
	}
	apps = slices.Clone(apps)
	return func(o *streamAccess) { o.read = append(o.read, apps...) }
}

// ACLSelectors returns the ACL selectors that a service user needs for the
// event streams, besides its own pattern ~<app>:*. With no option, the result
// is only the producer selector: XADD and XTRIM on the stream of app. The
// options add a consumer selector (see [ConsumeStreams] and
// [ConsumeAllStreams]) and a reader selector (see [ReadStreams]). The order is
// producer, consumer, reader. Key patterns are sorted and have no duplicates.
// A reader app that a consumer pattern covers is not in the reader selector.
//
// The ACL cannot isolate consumer groups, because the group name is an
// argument and not a key. See docs/usage.md.
//
// ACLSelectors panics if app does not match the app name pattern of
// [streams.GroupName], because an app with a space or ")" would add ACL rules.
func ACLSelectors(app string, access ...StreamAccess) string {
	mustApp(app)
	var o streamAccess
	for _, f := range access {
		f(&o)
	}
	for _, a := range o.consume {
		mustApp(a)
	}
	for _, a := range o.read {
		mustApp(a)
	}
	out := []string{"(~" + streams.StreamKey(app) + " +xadd +xtrim)"}

	var consume []string
	if o.consumeAll {
		consume = []string{streams.KeyPrefix + "*"}
	} else {
		consume = keysFor(o.consume)
	}
	if len(consume) > 0 {
		out = append(out, "("+prefixAll("~", consume)+" "+consumerCommands+")")
	}

	var read []string
	for _, k := range keysFor(o.read) {
		if o.consumeAll || slices.Contains(consume, k) {
			continue
		}
		read = append(read, k)
	}
	if len(read) > 0 {
		out = append(out, "("+prefixAll("%R~", read)+" "+readerCommands+")")
	}
	return strings.Join(out, " ")
}

// keysFor returns the sorted stream keys of apps, with no duplicates.
func keysFor(apps []string) []string {
	keys := make([]string, 0, len(apps))
	for _, a := range apps {
		keys = append(keys, streams.StreamKey(a))
	}
	slices.Sort(keys)
	return slices.Compact(keys)
}

func prefixAll(p string, keys []string) string {
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = p + k
	}
	return strings.Join(parts, " ")
}
