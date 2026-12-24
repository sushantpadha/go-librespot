package tracks

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync/atomic"

	librespot "github.com/devgianlu/go-librespot"
	"golang.org/x/exp/rand"
)

type pagedListItem[T any] struct {
	item    T
	pageIdx int
	itemIdx int
}

type pagedListInterator[T any] struct {
	list *pagedList[T]
	pos  int
	err  error
}

func (i *pagedListInterator[T]) prev() bool {
	if i.pos < 0 {
		panic(fmt.Sprintf("invalid paged list iterator position: %d", i.pos))
	}

	if i.pos == 0 {
		i.err = nil
		return false
	}

	i.pos--
	i.err = nil
	return true
}

func (i *pagedListInterator[T]) next(ctx context.Context) bool {
	for i.pos+1 >= len(i.list.list) {
		if pageIdx, err := i.list.fetchNextPage(ctx); errors.Is(err, io.EOF) {
			i.err = nil
			return false
		} else if err != nil {
			i.err = fmt.Errorf("failed moving to next index %d (page %d): %w", i.pos+1, pageIdx, err)
			return false
		}
	}

	i.pos++
	i.err = nil
	return true
}

func (i *pagedListInterator[T]) error() error {
	return i.err
}

func (i *pagedListInterator[T]) get() pagedListItem[T] {
	if i.pos < 0 {
		panic(fmt.Sprintf("invalid paged list iterator position: %d", i.pos))
	}

	return i.list.list[i.pos]
}

type pagedList[T any] struct {
	log librespot.Logger

	pages librespot.PageResolver[T]
	list  []pagedListItem[T]
	pos   int

	// nextPage is the page fetchNextPage asks for. It is a counter of its own
	// because a filtered page can add nothing to the list, and the last item
	// then no longer says which page comes next.
	nextPage int

	// keep, when set, decides which items of a page enter the list. Items keep
	// the page and index they had in the page, so the list reports positions in
	// the context rather than in the filtered list. See filterPages.
	keep func(T) bool

	// filtering is whether keep is set, readable from another goroutine while
	// a walk runs: release turns it off.
	filtering atomic.Bool

	// kept counts the items that passed keep, and held keeps those that did not
	// for as long as none has: if the context ends with nothing kept, they are
	// all it has to play.
	kept int
	held []pagedListItem[T]

	// ended is set once filtering has cut the context short, so that asking
	// for more does not fetch another run of pages.
	ended bool
}

// maxFilteredPages bounds how many pages in a row may be dropped whole before
// the filter gives up, so that a context that is endless and entirely filtered
// out cannot be fetched for ever.
const maxFilteredPages = 8

func newPagedList[T any](log librespot.Logger, pages librespot.PageResolver[T]) *pagedList[T] {
	return &pagedList[T]{log: log, pages: pages, list: nil, pos: -1}
}

func (l *pagedList[T]) iterHere() *pagedListInterator[T] {
	if l.pos < 0 {
		panic(fmt.Sprintf("invalid paged list position: %d", l.pos))
	}

	return &pagedListInterator[T]{list: l, pos: l.pos, err: nil}
}

func (l *pagedList[T]) iterStart() *pagedListInterator[T] {
	return &pagedListInterator[T]{list: l, pos: -1, err: nil}
}

func (l *pagedList[T]) moveStart(ctx context.Context) error {
	if len(l.list) == 0 {
		if pageIdx, err := l.fetchNextPage(ctx); errors.Is(err, io.EOF) {
			return fmt.Errorf("failed moving to start: no more pages as of %d", pageIdx)
		} else if err != nil {
			return fmt.Errorf("failed moving to start: %w", err)
		}
	}

	l.pos = 0
	return nil
}

// moveInjected puts item at the head of the loaded list and positions the list
// on it. The item belongs to no page, so it is marked with a negative page
// index: that keeps fetchNextPage asking for page 0 when nothing has been
// loaded yet, and lets callers tell it apart from a real context entry.
func (l *pagedList[T]) moveInjected(item T) {
	l.list = append([]pagedListItem[T]{{item, -1, -1}}, l.list...)
	l.pos = 0
}

func (l *pagedList[T]) move(iter *pagedListInterator[T]) {
	if iter.err != nil {
		panic("cannot move to errored paged list iterator")
	}

	l.pos = iter.pos
	return
}

func (l *pagedList[T]) get() pagedListItem[T] {
	if l.pos < 0 {
		panic(fmt.Sprintf("invalid paged list position: %d", l.pos))
	}

	return l.list[l.pos]
}

func (l *pagedList[T]) swap(i, j int) {
	if i < 0 || i >= len(l.list) || j < 0 || j >= len(l.list) {
		panic(fmt.Sprintf("invalid swap indices (i: %d, j: %d, len: %d)", i, j, len(l.list)))
	}

	l.list[i], l.list[j] = l.list[j], l.list[i]
	if i == l.pos {
		l.pos = j
	} else if j == l.pos {
		l.pos = i
	}
}

func (l *pagedList[T]) shuffle(rnd *rand.Rand) {
	if len(l.list) <= 1 {
		return
	}

	idx := l.pos
	for i := len(l.list) - 1; i > 0; i-- {
		j := rnd.Intn(i + 1)
		l.list[i], l.list[j] = l.list[j], l.list[i]
		if i == idx {
			idx = j
		} else if j == idx {
			idx = i
		}
	}
	l.pos = idx
}

func (l *pagedList[T]) unshuffle(rnd *rand.Rand) {
	if len(l.list) <= 1 {
		return
	}

	exchanges := make([]int, len(l.list)-1)
	for i := 0; i < len(l.list)-1; i++ {
		exchanges[i] = rnd.Intn(len(l.list) - i)
	}

	idx := l.pos
	for i := 1; i < len(l.list); i++ {
		j := exchanges[len(l.list)-i-1]
		l.list[i], l.list[j] = l.list[j], l.list[i]
		if i == idx {
			idx = j
		} else if j == idx {
			idx = i
		}
	}
	l.pos = idx
}

func (l *pagedList[T]) fetchNextPage(ctx context.Context) (int, error) {
	if l.ended {
		return l.nextPage, io.EOF
	}

	for run := 1; ; run++ {
		pageIdx := l.nextPage
		items, err := l.pages.Page(ctx, pageIdx)
		if err == nil && len(items) == 0 {
			err = fmt.Errorf("loaded an empty page for %d", pageIdx)
		}
		if err != nil {
			// The context ended, or its next page cannot be had, and the filter
			// dropped every item so far. That would leave nothing to play, so
			// play what was held. A cancelled walk says nothing about the
			// context, so it keeps them for the next one.
			if l.keep != nil && l.kept == 0 && len(l.held) > 0 && !errors.Is(ctx.Err(), context.Canceled) {
				l.log.Debugf("every item loaded was filtered out and page %d failed (%v), using them unfiltered (%d items)", pageIdx, err, len(l.held))
				return l.release(pageIdx - 1), nil
			}
			return pageIdx, err
		}
		l.nextPage++

		added := 0
		for itemIdx, item := range items {
			entry := pagedListItem[T]{item, pageIdx, itemIdx}
			switch {
			case l.keep == nil || l.keep(item):
				l.list = append(l.list, entry)
				l.kept++
				added++
			case l.kept == 0:
				l.held = append(l.held, entry)
			}
		}

		if added > 0 {
			l.held = nil
			l.log.Tracef("fetched new page %d with %d of %d items (list: %d)", pageIdx, added, len(items), len(l.list))
			return pageIdx, nil
		}

		// Nothing of this page passed. Another page may; ask for it, but only so
		// many times in a row.
		l.log.Tracef("page %d was filtered out entirely", pageIdx)
		if run >= maxFilteredPages {
			if l.kept == 0 {
				l.log.Debugf("%d pages in a row were filtered out, using the context unfiltered", run)
				return l.release(pageIdx), nil
			}

			// The context goes on, but only with items already seen: end it
			// here and let whatever follows pick something new.
			l.ended = true
			return pageIdx, io.EOF
		}
	}
}

// release puts back every item held, and stops filtering.
func (l *pagedList[T]) release(pageIdx int) int {
	l.list = append(l.list, l.held...)
	l.kept += len(l.held)
	l.held = nil
	l.keep = nil
	l.filtering.Store(false)
	return pageIdx
}

// pagedListState is everything a pagedList changes as it pages and is cleared,
// so that an attempt that clears and refetches it can be rolled back whole.
type pagedListState[T any] struct {
	list     []pagedListItem[T]
	pos      int
	nextPage int
	keep     func(T) bool
	kept     int
	held     []pagedListItem[T]
	ended    bool
}

// save returns the state to put back with restore. clear and fetchNextPage
// replace the slices rather than writing into them, so nothing is copied.
func (l *pagedList[T]) save() pagedListState[T] {
	return pagedListState[T]{l.list, l.pos, l.nextPage, l.keep, l.kept, l.held, l.ended}
}

func (l *pagedList[T]) restore(s pagedListState[T]) {
	l.list, l.pos, l.nextPage, l.keep, l.kept, l.held, l.ended = s.list, s.pos, s.nextPage, s.keep, s.kept, s.held, s.ended
	l.filtering.Store(s.keep != nil)
}

// clear empties the list to be fetched again from page 0. The filter stays as
// it is: a list that had fallen back to unfiltered is refetched unfiltered, so
// that its contents do not change midway.
func (l *pagedList[T]) clear() {
	l.list = nil
	l.pos = -1
	l.nextPage = 0
	l.kept = 0
	l.held = nil
	l.ended = false
}

func (l *pagedList[T]) len() int {
	return len(l.list)
}

// resident returns the items already loaded, oldest first, without fetching.
func (l *pagedList[T]) resident() []T {
	out := make([]T, 0, len(l.list))
	for _, item := range l.list {
		out = append(out, item.item)
	}
	return out
}
