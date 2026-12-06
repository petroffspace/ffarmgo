package farm

import (
	"math"
	"sync"

	"ffarmgo/internal/rng"
	"ffarmgo/internal/shaper"
)

const (
	fractalBaseLevel = 8
	fractalMaxLevel  = 48
	tileInner        = 16
	tileDim          = 19 // local coordinates [-1 .. 17] stored at indices [0 .. 18]
	maxGenTiles      = 8192
)

var lnPassDecay = math.Log(passDecay)

type tileKey struct {
	level uint8
	tx    int64
	ty    int64
}

type tileCacheEntry struct {
	key  tileKey
	tile *plasmaTile
}

type plasmaTile [tileDim][tileDim]float64

type fractalPlasma struct {
	mode           int
	seed           uint64
	base           []float32
	vMin, vMax     float64
	dMin, dMax     float64
	child          *Node
	childConst     bool
	constH         float64
	childHasDither bool
	evalEng        *Engine
	ctx            Ctx
	mu             sync.RWMutex
	curr           map[tileKey]*plasmaTile
	prev           map[tileKey]*plasmaTile
}

func treeHasOp(n *Node, name string) bool {
	if n == nil {
		return false
	}
	if n.Name == name {
		return true
	}
	for _, k := range n.Kids {
		if treeHasOp(k, name) {
			return true
		}
	}
	return false
}

func (e *Engine) fractalFractCtor(name string, mode int, g *growCtx, typ int, kids []*Node) *Node {
	fn := evalFractalRfract
	if mode == 1 {
		fn = evalFractalBfract
	}
	n := e.build(typ, nil, fn, name, g.dims)
	n.Flags = DepCoord

	seed31 := uint64(g.rng.NextUint31())
	rngState := g.rng.State()

	var child *Node
	if len(kids) > 0 {
		child = kids[0]
	}

	p := e.plasmaRaw(256, 256, mode, child, g.rng.Clone(), g.dims)

	var evalEng *Engine
	childConst := p.child == nil
	constH := 0.5
	childHasDither := false
	if p.child != nil {
		if p.child.Flags&(DepCoord|DepPixel) == 0 {
			childConst = true
			constH = p.child.Val.D[0]
		} else {
			childHasDither = treeHasOp(p.child, "dither")
			evalEng = &Engine{
				perm:          e.perm,
				dither:        rng.FromState(rng.DitherState),
				PlasmaN:       256,
				src:           e.src,
				ContinuousSrc: e.ContinuousSrc,
				FractalPlasma: true,
				fractalLevel:  fractalBaseLevel,
			}
		}
	}

	n.priv = &fractalPlasma{
		mode:           mode,
		seed:           splitMix64((seed31 << 32) ^ rngState ^ uint64(mode+1)),
		base:           p.grid,
		vMin:           p.vMin,
		vMax:           p.vMax,
		dMin:           p.dMin,
		dMax:           p.dMax,
		child:          p.child,
		childConst:     childConst,
		constH:         constH,
		childHasDither: childHasDither,
		evalEng:        evalEng,
		ctx:            p.ctx,
		curr:           make(map[tileKey]*plasmaTile),
		prev:           make(map[tileKey]*plasmaTile),
	}
	return n
}

func splitMix64(x uint64) uint64 {
	x += 0x9e3779b97f4a7c15
	x = (x ^ (x >> 30)) * 0xbf58476d1ce4e5b9
	x = (x ^ (x >> 27)) * 0x94d049bb133111eb
	return x ^ (x >> 31)
}

func fractalHash(seed uint64, level int, wgx, wgy int64) uint64 {
	h := seed ^ (uint64(level) * 0x9e3779b97f4a7c15)
	h = splitMix64(h ^ uint64(wgx)*0xbf58476d1ce4e5b9)
	h = splitMix64(h ^ uint64(wgy)*0x94d049bb133111eb)
	return h
}

func (fp *fractalPlasma) heightLocked(level int, wgx, wgy, n int64) float64 {
	if fp.childConst {
		return fp.constH
	}
	fp.ctx.U = float64(wgx) / float64(n)
	fp.ctx.V = float64(wgy) / float64(n)
	fp.ctx.IX = int32(wgx)
	fp.ctx.IY = int32(wgy)
	fp.evalEng.fractalLevel = level
	fp.evalEng.fractalLOD = 0
	if fp.childHasDither {
		fp.evalEng.dither = rng.FromState(rng.DitherState)
	}
	fp.evalEng.eval(fp.child, &fp.ctx)
	return fp.child.Val.D[0]
}

func (fp *fractalPlasma) dispLocked(level int, gx, gy int64, step int) float64 {
	n := int64(1) << level
	mask := n - 1
	wgx := gx & mask
	wgy := gy & mask

	h := fp.heightLocked(level, wgx, wgy, n)
	if math.IsNaN(h) || math.IsInf(h, 0) {
		h = 0.5
	}
	if h < 0 {
		h = 0
	} else if h > 4 {
		h = 4
	}
	hEff := h
	if hEff < 0.25 {
		hEff = 0.25
	}
	exp := 16*h + float64(step)*hEff
	scale := math.Exp(exp * lnPassDecay)

	bits := fractalHash(fp.seed, level, wgx, wgy)
	return shaper.ShapeU15(uint32(bits>>33), scale)
}

func (fp *fractalPlasma) getTileCached(n *Node, level int, tx, ty int64) *plasmaTile {
	if level < fractalBaseLevel {
		level = fractalBaseLevel
	} else if level > fractalMaxLevel {
		level = fractalMaxLevel
	}
	tilesPerAxis := int64(1) << (level - 4)
	tMask := tilesPerAxis - 1
	tx &= tMask
	ty &= tMask
	key := tileKey{level: uint8(level), tx: tx, ty: ty}

	if n != nil {
		if n.tileCache[0].key == key {
			return n.tileCache[0].tile
		}
		if n.tileCache[1].key == key {
			n.tileCache[0], n.tileCache[1] = n.tileCache[1], n.tileCache[0]
			return n.tileCache[0].tile
		}
	}

	tile := fp.getTileByKey(level, tx, ty, key)
	if n != nil {
		n.tileCache[1] = n.tileCache[0]
		n.tileCache[0] = tileCacheEntry{key: key, tile: tile}
	}
	return tile
}

func (fp *fractalPlasma) getTile(level int, tx, ty int64) *plasmaTile {
	if level < fractalBaseLevel {
		level = fractalBaseLevel
	} else if level > fractalMaxLevel {
		level = fractalMaxLevel
	}
	tilesPerAxis := int64(1) << (level - 4)
	tMask := tilesPerAxis - 1
	tx &= tMask
	ty &= tMask
	key := tileKey{level: uint8(level), tx: tx, ty: ty}
	return fp.getTileByKey(level, tx, ty, key)
}

func (fp *fractalPlasma) getTileByKey(level int, tx, ty int64, key tileKey) *plasmaTile {
	fp.mu.RLock()
	tile := fp.curr[key]
	if tile == nil {
		tile = fp.prev[key]
	}
	fp.mu.RUnlock()
	if tile != nil {
		return tile
	}

	fp.mu.Lock()
	defer fp.mu.Unlock()
	if tile = fp.curr[key]; tile != nil {
		return tile
	}
	if len(fp.curr) >= maxGenTiles {
		fp.prev = fp.curr
		fp.curr = make(map[tileKey]*plasmaTile, 256)
	}
	if tile = fp.prev[key]; tile != nil {
		fp.curr[key] = tile
		return tile
	}
	return fp.getTileLocked(level, tx, ty)
}

func (fp *fractalPlasma) getTileLocked(level int, tx, ty int64) *plasmaTile {
	tilesPerAxis := int64(1) << (level - 4)
	tMask := tilesPerAxis - 1
	tx &= tMask
	ty &= tMask
	key := tileKey{level: uint8(level), tx: tx, ty: ty}
	if tile := fp.curr[key]; tile != nil {
		return tile
	}
	if tile := fp.prev[key]; tile != nil {
		fp.curr[key] = tile
		return tile
	}

	tile := new(plasmaTile)
	if level == fractalBaseLevel {
		baseX := tx * tileInner
		baseY := ty * tileInner
		for j := -1; j <= 17; j++ {
			wy := (baseY + int64(j)) & 255
			row := wy * 256
			for i := -1; i <= 17; i++ {
				wx := (baseX + int64(i)) & 255
				tile[j+1][i+1] = float64(fp.base[row+wx])
			}
		}
		fp.curr[key] = tile
		return tile
	}

	parent := fp.getTileLocked(level-1, tx>>1, ty>>1)
	ox := int(tx&1) * 8
	oy := int(ty&1) * 8
	baseX := tx * tileInner
	baseY := ty * tileInner
	stepDiam := 2 * (level - 9)
	stepSq := stepDiam + 1

	// 1. Copy even-even parent vertices.
	for j := 0; j <= 16; j += 2 {
		pj := oy + (j >> 1) + 1
		for i := 0; i <= 16; i += 2 {
			pi := ox + (i >> 1) + 1
			tile[j+1][i+1] = parent[pj][pi]
		}
	}

	// 2. Diamond pass at odd-odd vertices.
	for j := -1; j <= 17; j += 2 {
		pj0 := oy + ((j - 1) >> 1) + 1
		pj1 := oy + ((j + 1) >> 1) + 1
		gy := baseY + int64(j)
		for i := -1; i <= 17; i += 2 {
			pi0 := ox + ((i - 1) >> 1) + 1
			pi1 := ox + ((i + 1) >> 1) + 1
			s := parent[pj0][pi0] + parent[pj1][pi0] + parent[pj0][pi1] + parent[pj1][pi1]
			d := fp.dispLocked(level, baseX+int64(i), gy, stepDiam)
			tile[j+1][i+1] = s*0.25 + d
		}
	}

	// 3. Square pass A: even i, odd j (vertical neighbors in parent, horizontal in diamond).
	for j := -1; j <= 17; j += 2 {
		pj0 := oy + ((j - 1) >> 1) + 1
		pj1 := oy + ((j + 1) >> 1) + 1
		gy := baseY + int64(j)
		for i := 0; i <= 16; i += 2 {
			pi := ox + (i >> 1) + 1
			s := parent[pj0][pi] + parent[pj1][pi] + tile[j+1][i] + tile[j+1][i+2]
			d := fp.dispLocked(level, baseX+int64(i), gy, stepSq)
			tile[j+1][i+1] = s*0.25 + d
		}
	}

	// 4. Square pass B: odd i, even j (horizontal neighbors in parent, vertical in diamond).
	for j := 0; j <= 16; j += 2 {
		pj := oy + (j >> 1) + 1
		gy := baseY + int64(j)
		for i := -1; i <= 17; i += 2 {
			pi0 := ox + ((i - 1) >> 1) + 1
			pi1 := ox + ((i + 1) >> 1) + 1
			s := parent[pj][pi0] + parent[pj][pi1] + tile[j][i+1] + tile[j+2][i+1]
			d := fp.dispLocked(level, baseX+int64(i), gy, stepSq)
			tile[j+1][i+1] = s*0.25 + d
		}
	}

	fp.curr[key] = tile
	return tile
}

func wrapUnit(u float64) float64 {
	if math.IsNaN(u) || math.IsInf(u, 0) {
		return 0
	}
	u = u - math.Floor(u)
	if u < 0 || u >= 1 {
		return 0
	}
	return u
}

func (fp *fractalPlasma) targetLevel(e *Engine) int {
	l := e.fractalLevel
	if l < fractalBaseLevel {
		return fractalBaseLevel
	}
	if l > fractalMaxLevel {
		return fractalMaxLevel
	}
	return l
}

func (fp *fractalPlasma) locate(n *Node, level int, u, v float64) (tile *plasmaTile, lx, ly int, sx, sy float64) {
	u = wrapUnit(u)
	v = wrapUnit(v)
	nGrid := float64(int64(1) << level)
	fx := u * nGrid
	fy := v * nGrid
	ix := int64(math.Floor(fx))
	iy := int64(math.Floor(fy))
	sx = fx - float64(ix)
	sy = fy - float64(iy)
	tx := ix >> 4
	ty := iy >> 4
	lx = int(ix - (tx << 4))
	ly = int(iy - (ty << 4))
	tile = fp.getTileCached(n, level, tx, ty)
	return tile, lx, ly, sx, sy
}

func bilerp(v00, v10, v01, v11, sx, sy float64) float64 {
	a := v00 + (v10-v00)*sx
	b := v01 + (v11-v01)*sx
	return a + (b-a)*sy
}

func (fp *fractalPlasma) targetLOD(e *Engine) float64 {
	lod := e.fractalLOD
	if lod <= 0 || math.IsNaN(lod) || math.IsInf(lod, 0) {
		return float64(fp.targetLevel(e))
	}
	if lod < float64(fractalBaseLevel) {
		return float64(fractalBaseLevel)
	}
	if lod > float64(fractalMaxLevel) {
		return float64(fractalMaxLevel)
	}
	return lod
}

func (fp *fractalPlasma) sampleRfractAtLevel(n *Node, level int, u, v float64) float64 {
	tile, lx, ly, sx, sy := fp.locate(n, level, u, v)
	val := bilerp(
		tile[ly+1][lx+1],
		tile[ly+1][lx+2],
		tile[ly+2][lx+1],
		tile[ly+2][lx+2],
		sx, sy,
	)
	rngV := fp.vMax - fp.vMin
	if rngV <= 0 || math.IsNaN(rngV) {
		return 0
	}
	return clamp01((val - fp.vMin) / rngV)
}

func evalFractalRfract(e *Engine, n *Node, c *Ctx) {
	fp := n.priv.(*fractalPlasma)
	lod := fp.targetLOD(e)
	lo := int(math.Floor(lod))
	frac := lod - float64(lo)
	vLo := fp.sampleRfractAtLevel(n, lo, c.U, c.V)
	if frac < 1e-6 || lo >= fractalMaxLevel {
		n.Val.D[0] = vLo
		return
	}
	alpha := frac * frac * (3 - 2*frac)
	vHi := fp.sampleRfractAtLevel(n, lo+1, c.U, c.V)
	n.Val.D[0] = vLo + (vHi-vLo)*alpha
}

func (fp *fractalPlasma) sampleBfractAtLevel(n *Node, level int, u, v float64) (float64, float64) {
	tile, lx, ly, sx, sy := fp.locate(n, level, u, v)
	slopeScale := math.Ldexp(1.0, level-fractalBaseLevel)

	dx00 := (tile[ly+1][lx+1] - tile[ly+1][lx]) * slopeScale
	dx10 := (tile[ly+1][lx+2] - tile[ly+1][lx+1]) * slopeScale
	dx01 := (tile[ly+2][lx+1] - tile[ly+2][lx]) * slopeScale
	dx11 := (tile[ly+2][lx+2] - tile[ly+2][lx+1]) * slopeScale

	dy00 := (tile[ly+1][lx+1] - tile[ly][lx+1]) * slopeScale
	dy10 := (tile[ly+1][lx+2] - tile[ly][lx+2]) * slopeScale
	dy01 := (tile[ly+2][lx+1] - tile[ly+1][lx+1]) * slopeScale
	dy11 := (tile[ly+2][lx+2] - tile[ly+1][lx+2]) * slopeScale

	dx := bilerp(dx00, dx10, dx01, dx11, sx, sy)
	dy := bilerp(dy00, dy10, dy01, dy11, sx, sy)

	rngD := fp.dMax - fp.dMin
	if rngD <= 0 || math.IsNaN(rngD) {
		return 0, 0
	}
	b0 := clamp01((dx-fp.dMin)/rngD) - 0.5
	b1 := clamp01((dy-fp.dMin)/rngD) - 0.5
	return b0 + b0, b1 + b1
}

func evalFractalBfract(e *Engine, n *Node, c *Ctx) {
	fp := n.priv.(*fractalPlasma)
	lod := fp.targetLOD(e)
	lo := int(math.Floor(lod))
	frac := lod - float64(lo)
	xLo, yLo := fp.sampleBfractAtLevel(n, lo, c.U, c.V)
	if frac < 1e-6 || lo >= fractalMaxLevel {
		n.Val.D[0], n.Val.D[1], n.Val.Flag = xLo, yLo, 0
		return
	}
	alpha := frac * frac * (3 - 2*frac)
	xHi, yHi := fp.sampleBfractAtLevel(n, lo+1, c.U, c.V)
	n.Val.D[0] = xLo + (xHi-xLo)*alpha
	n.Val.D[1] = yLo + (yHi-yLo)*alpha
	n.Val.Flag = 0
}
