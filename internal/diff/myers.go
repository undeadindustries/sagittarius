package diff

import "errors"

// MaxDiffLines caps the combined line count (len(before) + len(after)) accepted
// by Myers diffing so huge generated files cannot stall or exhaust memory.
const MaxDiffLines = 200_000

// MaxDiffEdits caps the total edit distance (insertions + deletions) explored
// by Myers diffing before falling back to ErrTooLarge.
const MaxDiffEdits = 5_000

// ErrTooLarge reports that a diff exceeded MaxDiffLines or MaxDiffEdits.
var ErrTooLarge = errors.New("diff too large")

// myersOps computes a minimal line-level edit script from a to b using Myers'
// O((N+M)*D) linear-space divide-and-conquer algorithm (Myers 1986, Section 4b).
// It returns ErrTooLarge when len(a)+len(b) > MaxDiffLines or the shortest edit
// distance exceeds MaxDiffEdits.
func myersOps(a, b []string) ([]diffOp, error) {
	if len(a)+len(b) > MaxDiffLines {
		return nil, ErrTooLarge
	}
	// Allocate frontier slices once and reuse them across recursive splits.
	// halfLimit bounds the per-direction step count for total edit distance <= MaxDiffEdits.
	halfLimit := (MaxDiffEdits + 1) / 2
	maxHalf := (len(a) + len(b) + 1) / 2
	if maxHalf > halfLimit {
		maxHalf = halfLimit
	}
	stride := 2*maxHalf + 3
	ws := myersWorkspace{
		vf: make([]int, stride),
		vb: make([]int, stride),
	}

	var ops []diffOp
	if err := ws.diffRange(a, b, 0, 0, MaxDiffEdits, &ops); err != nil {
		return nil, err
	}
	return ops, nil
}

type myersWorkspace struct {
	vf []int
	vb []int
}

type middleSplit struct {
	// For forward-owned middle edit (odd delta):
	//   left:  [0..prevX) x [0..prevY)
	//   edit:  (prevX, prevY) -> (editX, editY)
	//   snake: (editX, editY) -> (snakeEndX, snakeEndY)
	//   right: [snakeEndX..n) x [snakeEndY..m)
	//
	// For reverse-owned middle edit (even delta):
	//   left:  [0..snakeStartX) x [0..snakeStartY)
	//   snake: (snakeStartX, snakeStartY) -> (editStartX, editStartY)
	//   edit:  (editStartX, editStartY) -> (editEndX, editEndY)
	//   right: [editEndX..n) x [editEndY..m)
	forward bool
	// Left subproblem ends at (leftX, leftY).
	leftX, leftY int
	// Right subproblem starts at (rightX, rightY).
	rightX, rightY int
	// Edit step runs (editFromX, editFromY) -> (editToX, editToY) with Manhattan length 1.
	editFromX, editFromY int
	editToX, editToY     int
	// Equal snake runs (snakeFromX, snakeFromY) -> (snakeToX, snakeToY).
	snakeFromX, snakeFromY int
	snakeToX, snakeToY     int
	// Remaining edit budgets for left and right subproblems.
	leftBudget  int
	rightBudget int
}

// diffRange appends the edit script for a vs b (whose indices start at aOff and
// bOff in the original slices) into out, enforcing total edit budget maxD.
func (ws *myersWorkspace) diffRange(a, b []string, aOff, bOff, maxD int, out *[]diffOp) error {
	// Trim common prefix.
	prefix := 0
	for prefix < len(a) && prefix < len(b) && a[prefix] == b[prefix] {
		*out = append(*out, diffOp{kind: opEqual, a: aOff + prefix, b: bOff + prefix})
		prefix++
	}
	a = a[prefix:]
	b = b[prefix:]
	aOff += prefix
	bOff += prefix

	// Trim common suffix; append it after the middle script.
	suffix := 0
	for suffix < len(a) && suffix < len(b) && a[len(a)-1-suffix] == b[len(b)-1-suffix] {
		suffix++
	}
	aMid := a[:len(a)-suffix]
	bMid := b[:len(b)-suffix]

	if len(aMid) == 0 {
		if len(bMid) > maxD {
			return ErrTooLarge
		}
		for j := range bMid {
			*out = append(*out, diffOp{kind: opInsert, a: -1, b: bOff + j})
		}
	} else if len(bMid) == 0 {
		if len(aMid) > maxD {
			return ErrTooLarge
		}
		for i := range aMid {
			*out = append(*out, diffOp{kind: opDelete, a: aOff + i, b: -1})
		}
	} else {
		split, err := ws.findMiddle(aMid, bMid, maxD)
		if err != nil {
			return err
		}
		if err := ws.diffRange(aMid[:split.leftX], bMid[:split.leftY], aOff, bOff, split.leftBudget, out); err != nil {
			return err
		}
		if split.forward {
			emitSingleEdit(split.editFromX, split.editFromY, split.editToX, split.editToY, aOff, bOff, out)
			emitSnake(split.snakeFromX, split.snakeFromY, split.snakeToX, split.snakeToY, aOff, bOff, out)
		} else {
			emitSnake(split.snakeFromX, split.snakeFromY, split.snakeToX, split.snakeToY, aOff, bOff, out)
			emitSingleEdit(split.editFromX, split.editFromY, split.editToX, split.editToY, aOff, bOff, out)
		}
		if err := ws.diffRange(aMid[split.rightX:], bMid[split.rightY:], aOff+split.rightX, bOff+split.rightY, split.rightBudget, out); err != nil {
			return err
		}
	}

	aSufStart := aOff + len(aMid)
	bSufStart := bOff + len(bMid)
	for k := 0; k < suffix; k++ {
		*out = append(*out, diffOp{kind: opEqual, a: aSufStart + k, b: bSufStart + k})
	}
	return nil
}

func emitSingleEdit(fromX, fromY, toX, toY, aOff, bOff int, out *[]diffOp) {
	if toX > fromX {
		*out = append(*out, diffOp{kind: opDelete, a: aOff + fromX, b: -1})
		return
	}
	if toY > fromY {
		*out = append(*out, diffOp{kind: opInsert, a: -1, b: bOff + fromY})
	}
}

func emitSnake(fromX, fromY, toX, toY, aOff, bOff int, out *[]diffOp) {
	n := toX - fromX
	for i := 0; i < n; i++ {
		*out = append(*out, diffOp{kind: opEqual, a: aOff + fromX + i, b: bOff + fromY + i})
	}
}

// findMiddle runs bidirectional Myers search on non-empty a and b (with no
// shared prefix/suffix) and returns a split whose single middle edit strictly
// reduces both subproblems' edit distances.
func (ws *myersWorkspace) findMiddle(a, b []string, maxD int) (middleSplit, error) {
	n, m := len(a), len(b)
	delta := n - m
	odd := (delta & 1) != 0

	maxHalf := (n + m + 1) / 2
	budgetHalf := (maxD + 1) / 2
	if maxHalf > budgetHalf {
		maxHalf = budgetHalf
	}
	off := maxHalf + 1
	used := 2*maxHalf + 3
	vf := ws.vf[:used]
	vb := ws.vb[:used]

	for i := range vf {
		vf[i] = -1
		vb[i] = -1
	}

	// d = 0: start at (0, 0) forward and (rx=0, ry=0) reverse. Since common
	// prefix/suffix were already trimmed, neither snake can advance at d = 0.
	vf[off] = 0
	vb[off] = 0

	for d := 1; d <= maxHalf; d++ {
		// Forward step d (total edit distance 2*d - 1 if it meets reverse d-1).
		if 2*d-1 > maxD {
			return middleSplit{}, ErrTooLarge
		}
		for k := -d; k <= d; k += 2 {
			prevX, prevY, x0, y0, ok := pickForwardStep(vf, off, k, d, n, m)
			if !ok {
				vf[off+k] = -1
				continue
			}
			x, y := x0, y0
			for x < n && y < m && a[x] == b[y] {
				x++
				y++
			}
			vf[off+k] = x

			if odd {
				rk := delta - k
				if rk >= -(d-1) && rk <= d-1 && vb[off+rk] >= 0 && x+vb[off+rk] >= n {
					return middleSplit{
						forward:     true,
						leftX:       prevX,
						leftY:       prevY,
						editFromX:   prevX,
						editFromY:   prevY,
						editToX:     x0,
						editToY:     y0,
						snakeFromX:  x0,
						snakeFromY:  y0,
						snakeToX:    x,
						snakeToY:    y,
						rightX:      x,
						rightY:      y,
						leftBudget:  d - 1,
						rightBudget: d - 1,
					}, nil
				}
			}
		}

		// Reverse step d (total edit distance 2*d if it meets forward d).
		if 2*d > maxD {
			return middleSplit{}, ErrTooLarge
		}
		for rk := -d; rk <= d; rk += 2 {
			prevRX, prevRY, rx0, ry0, ok := pickForwardStep(vb, off, rk, d, n, m)
			if !ok {
				vb[off+rk] = -1
				continue
			}
			rx, ry := rx0, ry0
			for rx < n && ry < m && a[n-1-rx] == b[m-1-ry] {
				rx++
				ry++
			}
			vb[off+rk] = rx

			if !odd {
				k := delta - rk
				if k >= -d && k <= d && vf[off+k] >= 0 && vf[off+k]+rx >= n {
					x1, y1 := n-rx, m-ry
					x2, y2 := n-rx0, m-ry0
					ex, ey := n-prevRX, m-prevRY
					return middleSplit{
						forward:     false,
						leftX:       x1,
						leftY:       y1,
						snakeFromX:  x1,
						snakeFromY:  y1,
						snakeToX:    x2,
						snakeToY:    y2,
						editFromX:   x2,
						editFromY:   y2,
						editToX:     ex,
						editToY:     ey,
						rightX:      ex,
						rightY:      ey,
						leftBudget:  d,
						rightBudget: d - 1,
					}, nil
				}
			}
		}
	}
	return middleSplit{}, ErrTooLarge
}

// pickForwardStep selects the best in-bounds predecessor on diagonal k at step
// d from the frontier v (used symmetrically for both forward and reverse grids).
func pickForwardStep(v []int, off, k, d, n, m int) (prevX, prevY, x0, y0 int, ok bool) {
	var downOK, rightOK bool
	var dx, dy, rx, ry int

	if k < d && v[off+k+1] >= 0 {
		dx = v[off+k+1]
		dy = dx - k
		if dx >= 0 && dx <= n && dy >= 0 && dy <= m {
			downOK = true
		}
	}
	if k > -d && v[off+k-1] >= 0 {
		rx = v[off+k-1] + 1
		ry = rx - k
		if rx >= 0 && rx <= n && ry >= 0 && ry <= m {
			rightOK = true
		}
	}

	switch {
	case !downOK && !rightOK:
		return 0, 0, 0, 0, false
	case downOK && (!rightOK || rx <= dx):
		return dx, dy - 1, dx, dy, true
	default:
		return rx - 1, ry, rx, ry, true
	}
}
