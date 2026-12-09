package chartdata

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"

	"ibsolver/internal/domain"
	"ibsolver/internal/ode"
)

func ptrFloat(v float64) *float64 { return &v }

var errBallisticsDomain = errors.New("state left physical domain")

type ballisticsParams struct {
	pmax, d, q, vdz, ls, ns, hi, afi, pfor float64
	kt, tn, omega, w0, ro, tg15, ku1       float64
	f15, u15, svod, pvos, tvos             float64
	forma                                  int

	hasBarrelMass              bool
	sigmaE, nk, nc, nd, ksogl  float64
}

func resolveBallisticsParams(input domain.PreparationInputs) (ballisticsParams, error) {
	if err := input.Validate(); err != nil {
		return ballisticsParams{}, err
	}

	var missing []string
	var invalid []string

	requirePositive := func(name string, v *float64) float64 {
		if v == nil {
			missing = append(missing, name)
			return 0
		}
		if *v <= 0 {
			invalid = append(invalid, fmt.Sprintf("%s має бути > 0", name))
			return 0
		}
		return *v
	}
	requireNonNegative := func(name string, v *float64) float64 {
		if v == nil {
			missing = append(missing, name)
			return 0
		}
		if *v < 0 {
			invalid = append(invalid, fmt.Sprintf("%s має бути ≥ 0", name))
			return 0
		}
		return *v
	}
	requireAny := func(name string, v *float64) float64 {
		if v == nil {
			missing = append(missing, name)
			return 0
		}
		return *v
	}

	var p ballisticsParams
	p.pmax = requirePositive("PMAX", input.Pmax)
	p.vdz = requirePositive("VDZ", input.Vd)
	p.d = requirePositive("D", input.D)
	p.q = requirePositive("Q", input.Q)
	p.ns = requirePositive("NS", input.Ns)
	p.hi = requirePositive("HI", input.Hi)
	p.afi = requirePositive("AFI", input.Af)
	p.pfor = requireNonNegative("PFOR", input.Pfor)
	p.ls = requirePositive("LS", input.Lc)
	p.kt = requireNonNegative("KT", input.Kt)
	p.tn = requireAny("TN", input.Tn)
	if input.Forma == nil {
		missing = append(missing, "FORMA")
	} else {
		p.forma = *input.Forma
	}
	p.omega = requirePositive("OMEGA", input.Omega)
	p.w0 = requirePositive("W0", input.W0)
	p.ro = requirePositive("RO", input.Ro)
	p.tg15 = requirePositive("TG15", input.Tg15)
	p.ku1 = requireNonNegative("KU1", input.Ku1)
	p.f15 = requirePositive("F15", input.F1)
	p.u15 = requirePositive("U15", input.U15)
	p.svod = requirePositive("SVOD", input.Svod)
	p.pvos = requirePositive("PVOS", input.Pvos)
	p.tvos = requirePositive("TVOS", input.Tvos)

	if len(missing) > 0 {
		return ballisticsParams{}, fmt.Errorf("Заповніть обов’язкові параметри балістики: %s", strings.Join(missing, ", "))
	}
	if len(invalid) > 0 {
		return ballisticsParams{}, fmt.Errorf("Некоректні параметри балістики: %s", strings.Join(invalid, "; "))
	}

	// Optional barrel-mass strength group: all absent -> skip; partial or <= 0 -> error.
	strengthFields := []struct {
		name string
		val  *float64
		dst  *float64
	}{
		{"SIGMAE", input.SigmaE, &p.sigmaE},
		{"NK", input.Nk, &p.nk},
		{"NC", input.Nc, &p.nc},
		{"ND", input.Nd, &p.nd},
		{"KSOGL", input.Ksogl, &p.ksogl},
	}
	presentCount := 0
	for _, sf := range strengthFields {
		if sf.val != nil {
			presentCount++
		}
	}
	if presentCount > 0 {
		var missingStrength []string
		var invalidStrength []string
		for _, sf := range strengthFields {
			if sf.val == nil {
				missingStrength = append(missingStrength, sf.name)
			} else if *sf.val <= 0 {
				invalidStrength = append(invalidStrength, fmt.Sprintf("%s має бути > 0", sf.name))
			} else {
				*sf.dst = *sf.val
			}
		}
		if len(missingStrength) > 0 {
			return ballisticsParams{}, fmt.Errorf("Для розрахунку маси ствола заповніть усі п’ять параметрів (або очистьте всі); відсутні: %s", strings.Join(missingStrength, ", "))
		}
		if len(invalidStrength) > 0 {
			return ballisticsParams{}, fmt.Errorf("Некоректні параметри міцності ствола: %s", strings.Join(invalidStrength, "; "))
		}
		p.hasBarrelMass = true
	}

	// Physical consistency checks.
	deltaT := p.tn - 15.0
	if p.tg15+deltaT <= 0 {
		return ballisticsParams{}, fmt.Errorf("Температура горіння TGOR = TG15 + (TN − 15) має бути додатною")
	}
	if 1.0-p.kt*deltaT <= 0 {
		return ballisticsParams{}, fmt.Errorf("Температурна поправка швидкості горіння 1 − KT·(TN − 15) має бути додатною")
	}
	s := p.ns * p.d * p.d
	l0 := p.w0 / s
	lkam := l0 / p.hi
	if p.ls-lkam <= 0 {
		return ballisticsParams{}, fmt.Errorf("Довжина камори (Lkam = %.4g м) перевищує або дорівнює загальній довжині ствола LS (%.4g м)", lkam, p.ls)
	}
	if p.w0 <= p.omega/p.ro {
		return ballisticsParams{}, fmt.Errorf("Об’єм пороху (OMEGA/RO = %.4g куб.м) перевищує або дорівнює об’єму камори W0 (%.4g куб.м)", p.omega/p.ro, p.w0)
	}

	return p, nil
}

// Ballistics solves the historical interior ballistics initial-value problem
// from OZVB-3A and the Slukhotsky model using adaptive Dormand-Prince RK45
// with exact phase-event localization, yielding 6 time-series curves:
// P (pressure), T (temperature), V (velocity), L (travel), PSI (relative burnt fraction),
// and G (gas inflow rate).
func Ballistics(ctx context.Context, input domain.PreparationInputs) (domain.Run, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	bp, err := resolveBallisticsParams(input)
	if err != nil {
		return domain.Run{}, err
	}

	// 1. Derive charge and geometry parameters (BAS lines 113-200)
	s := bp.ns * bp.d * bp.d
	l0 := bp.w0 / s
	lkam := l0 / bp.hi
	ld := bp.ls - lkam
	lad := ld / l0

	var kappa, lambda, mu float64
	sis, psis, zk := 1.0, 0.0, 1.0
	kap2, lam2 := 0.0, 0.0
	switch bp.forma {
	case 1:
		kappa, lambda, mu = 3.0, -1.0, 1.0/3.0
	case 2:
		kappa, lambda, mu = 2.1, -0.5714, 0.04762
	case 3:
		kappa, lambda, mu = 1.2, -0.175, 0.0083
	case 4:
		kappa, lambda, mu = 1.06, -0.0571, 0.000472
	case 5:
		kappa, lambda, mu = 1.394, -0.283, 0.0
	case 6:
		kappa, lambda, mu = 1.0267, -0.026, 0.0
	case 7:
		kappa, lambda, mu = 0.714, 0.2216, -0.0243
		sis, psis, zk = 1.3703, 0.8549, 1.532
		kap2, lam2 = 0.5455, -0.94
	default:
		return domain.Run{}, fmt.Errorf("Форма зерна має бути цілим номером від 1 до 7")
	}
	ek := bp.svod
	if bp.forma == 7 {
		ek = bp.svod * zk
	}

	c4 := bp.omega / bp.q / 3.0
	fi := bp.afi + c4*(lad+1.0/bp.hi)/(lad+1.0)

	// Thermodynamic constants
	deltaT := bp.tn - 15.0
	tgor := bp.tg15 + deltaT
	rGas := bp.f15 / bp.tg15
	fPow := rGas * tgor
	kovol := 950.0 / fPow
	teta := 19e4 / fPow
	kAd := teta + 1.0
	c0 := bp.omega / bp.ro
	c1 := kovol - 1.0/bp.ro
	c2 := kAd * s
	c3 := teta * s
	u1 := bp.u15 / (1.0 - bp.kt*deltaT)
	ze := fPow * bp.omega / teta / 100.0
	c5 := 2.0 * lambda
	c6 := 3.0 * mu
	c7 := kappa * bp.omega / bp.svod
	c8 := s / (fi * bp.q)
	c9 := 0.3e-3 * math.Pow(bp.d, 0.8)
	gmax := 2.0 * bp.omega * bp.vdz / ld

	// 2. Smooth phase-parameterized RHS (BAS lines 1150-1260)
	evalState := func(currY []float64, moveFlag, faza2Flag, kgFlag bool) ([6]float64, float64, float64, error) {
		p, temp, e, _, v, l := currY[0], currY[1], currY[2], currY[3], currY[4], currY[5]
		if p <= 0 || temp <= 0 {
			return [6]float64{}, 0, 0, errBallisticsDomain
		}
		if !moveFlag {
			v, l = 0.0, 0.0
		}
		var psi, g, f3 float64
		if kgFlag {
			g = 0.0
			psi = 1.0
			f3 = 0.0
		} else {
			z := e / bp.svod
			if z < 0 {
				z = 0
			}
			var sigma float64
			if bp.forma == 7 && faza2Flag {
				z7 := z - 1.0
				lz7 := lam2 * z7
				sigma = sis * (1.0 + 2.0*lz7)
				psi = psis + kap2*z7*(1.0+lz7)
			} else {
				sigma = 1.0 + c5*z + c6*z*z
				psi = kappa * z * (1.0 + lambda*z + mu*z*z)
			}
			if sigma < 0 {
				sigma = 0
			}
			if psi < 0 {
				psi = 0
			}
			if psi > 1.0 {
				psi = 1.0
			}
			u1f := u1 * (1.0 + bp.ku1*z)
			f3 = u1f * p
			g = c7 * sigma * f3
		}

		w := bp.w0 - c0*(1.0-psi) + s*l
		if w <= 0 {
			return [6]float64{}, 0, 0, errBallisticsDomain
		}
		a1 := (rGas*temp + kovol*p) / w / rGas
		a2 := p * v
		if a2 < 0 {
			a2 = 0
		}
		f4 := c9 * math.Pow(a2, 0.8) * temp * (l + l0)
		poteriq := teta * f4

		var f5, f6 float64
		if moveFlag {
			f5 = c8 * p
			f6 = v
		}

		f1Deriv := a1 / temp * ((fPow+c1*p)*g - c2*a2 - poteriq)
		f2Deriv := a1 / p * ((fPow-rGas*temp)*g - c3*a2 - poteriq)
		return [6]float64{f1Deriv, f2Deriv, f3, f4, f5, f6}, psi, g, nil
	}

	makeRHS := func(moveFlag, faza2Flag, kgFlag bool) ode.RHS {
		return func(_ float64, currY, dy []float64) error {
			d, _, _, evalErr := evalState(currY, moveFlag, faza2Flag, kgFlag)
			if evalErr != nil {
				return evalErr
			}
			copy(dy, d[:])
			return nil
		}
	}

	// 3. Adaptive Dormand-Prince RK45 integration with exact event localization
	scales := [6]float64{bp.pmax, tgor, ek, ze * 5.0, bp.vdz, ld}
	const rtol = 1e-8
	var atol [6]float64
	for i := range scales {
		atol[i] = scales[i] * 1e-10
	}

	tEst := math.Max(1e-5, 2.0*ld/bp.vdz)
	maxStep := math.Max(1e-7, math.Min(1e-4, tEst/600.0))
	const minStep = 1e-15
	const maxSteps = 200000
	maxTime := math.Max(1.0, 200.0*tEst)

	y := []float64{bp.pvos, bp.tvos, 0.0, 0.0, 0.0, 0.0}
	yNext := make([]float64, 6)
	yTrial := make([]float64, 6)
	errEst := make([]float64, 6)

	t := 0.0
	h := math.Min(1e-9, maxStep)
	move := bp.pvos >= bp.pfor
	faza2 := false
	kg := false

	type point struct {
		t   float64
		p   float64
		ts  float64
		v   float64
		l   float64
		psi float64
		g   float64
		e   float64
	}

	makePoint := func(tm float64, st []float64, mv, f2, kgg bool) (point, [6]float64, error) {
		derivs, psi, g, evalErr := evalState(st, mv, f2, kgg)
		if evalErr != nil {
			return point{}, [6]float64{}, evalErr
		}
		e := st[2]
		if e > ek {
			e = ek
		}
		if e < 0 {
			e = 0
		}
		return point{
			t:   tm,
			p:   st[0] / 1e6, // store pressure in MPa for clean series scaling
			ts:  st[1],
			v:   st[4],
			l:   st[5],
			psi: psi,
			g:   g,
			e:   e,
		}, derivs, nil
	}

	initPt, _, err := makePoint(0.0, y, move, faza2, kg)
	if err != nil {
		return domain.Run{}, fmt.Errorf("Некоректний початковий стан балістики: %w", err)
	}
	rawPoints := make([]point, 0, 1024)
	rawPoints = append(rawPoints, initPt)

	pMax, tMax, lMax := y[0], 0.0, 0.0
	peakPt := initPt
	lkg := 0.0
	reachedMuzzle := false

	eventCrossed := func(st []float64) bool {
		if !move && st[0] >= bp.pfor {
			return true
		}
		if bp.forma == 7 && !faza2 && !kg && st[2] >= bp.svod {
			return true
		}
		if !kg && st[2] >= ek {
			return true
		}
		if move && st[5] >= ld {
			return true
		}
		return false
	}

	for attempt := 0; attempt < maxSteps; attempt++ {
		if err := ctx.Err(); err != nil {
			return domain.Run{}, err
		}
		if t > maxTime {
			return domain.Run{}, fmt.Errorf("Перевищено граничний час інтегрування (%.3g с): снаряд не досяг дульного зрізу", maxTime)
		}
		if !move && kg && y[0] < bp.pfor {
			return domain.Run{}, fmt.Errorf("Заряд згорів повністю, але тиск (%.2f МПа) не досяг тиску форсування PFOR (%.2f МПа) — снаряд не зрушив з місця", y[0]/1e6, bp.pfor/1e6)
		}

		rhs := makeRHS(move, faza2, kg)
		stepErr := ode.Step(rhs, t, h, y, yNext, errEst)
		if stepErr != nil {
			if h <= minStep {
				return domain.Run{}, fmt.Errorf("Інтегратор балістики не може продовжити при мінімальному кроці: %w", stepErr)
			}
			h = math.Max(minStep, h*0.5)
			continue
		}

		ratio := 0.0
		for i := range y {
			scale := atol[i] + rtol*math.Max(math.Abs(y[i]), math.Abs(yNext[i]))
			r := math.Abs(errEst[i]) / scale
			if math.IsNaN(r) || math.IsInf(r, 0) {
				ratio = math.Inf(1)
				break
			}
			if r > ratio {
				ratio = r
			}
		}
		if ratio > 1.0 {
			if h <= minStep {
				return domain.Run{}, fmt.Errorf("Не вдалося досягти заданої точності інтегрування на кроці t = %.4g мс", t*1000)
			}
			factor := 0.5
			if !math.IsInf(ratio, 0) {
				factor = math.Max(0.2, 0.9*math.Pow(ratio, -0.2))
			}
			h = math.Max(minStep, h*factor)
			continue
		}

		// Accepted step: localize earliest phase/terminal event inside (0, h].
		stepUsed := h
		if eventCrossed(yNext) {
			lo, hiH := 0.0, h
			bestY := append([]float64(nil), yNext...)
			for iter := 0; iter < 52; iter++ {
				mid := 0.5 * (lo + hiH)
				if mid <= lo || mid >= hiH {
					break
				}
				if err := ode.Step(rhs, t, mid, y, yTrial, nil); err != nil || eventCrossed(yTrial) {
					hiH = mid
					if err == nil {
						copy(bestY, yTrial)
					}
				} else {
					lo = mid
				}
				if hiH-lo <= math.Max(1e-15, 1e-12*h) {
					break
				}
			}
			stepUsed = hiH
			copy(yNext, bestY)
		}

		// Locate exact pressure peak (dp/dt changing from >0 to <=0) inside the accepted step.
		dPrev, _, _, prevErr := evalState(y, move, faza2, kg)
		dNext, _, _, nextErr := evalState(yNext, move, faza2, kg)
		if prevErr == nil && nextErr == nil && dPrev[0] > 0 && dNext[0] <= 0 {
			lo, hiH := 0.0, stepUsed
			for iter := 0; iter < 44; iter++ {
				mid := 0.5 * (lo + hiH)
				if mid <= lo || mid >= hiH {
					break
				}
				if err := ode.Step(rhs, t, mid, y, yTrial, nil); err == nil {
					if dm, _, _, dmErr := evalState(yTrial, move, faza2, kg); dmErr == nil && dm[0] > 0 {
						lo = mid
					} else {
						hiH = mid
					}
				} else {
					hiH = mid
				}
				if hiH-lo <= math.Max(1e-15, 1e-12*stepUsed) {
					break
				}
			}
			mid := 0.5 * (lo + hiH)
			if mid > 0 && ode.Step(rhs, t, mid, y, yTrial, nil) == nil && yTrial[0] > pMax {
				if pt, _, ptErr := makePoint(t+mid, yTrial, move, faza2, kg); ptErr == nil {
					pMax = yTrial[0]
					tMax = t + mid
					lMax = yTrial[5]
					peakPt = pt
				}
			}
		}

		t += stepUsed
		copy(y, yNext)

		// Apply phase transitions at the localized event boundary.
		if !move && y[0] >= bp.pfor {
			move = true
		}
		if bp.forma == 7 && !faza2 && !kg && y[2] >= bp.svod {
			faza2 = true
		}
		if !kg && y[2] >= ek {
			kg = true
			y[2] = ek
			lkg = y[5]
		}

		pt, _, ptErr := makePoint(t, y, move, faza2, kg)
		if ptErr != nil {
			return domain.Run{}, fmt.Errorf("Некоректний стан інтегрування при t = %.4g мс: %w", t*1000, ptErr)
		}
		if y[0] > pMax {
			pMax = y[0]
			tMax = t
			lMax = y[5]
			peakPt = pt
		}

		if len(rawPoints) == 0 || pt.t > rawPoints[len(rawPoints)-1].t {
			rawPoints = append(rawPoints, pt)
		} else {
			rawPoints[len(rawPoints)-1] = pt
		}

		if move && y[5] >= ld {
			reachedMuzzle = true
			break
		}

		factor := 5.0
		if ratio > 0 {
			factor = math.Max(0.2, math.Min(5.0, 0.9*math.Pow(ratio, -0.2)))
		}
		h = math.Max(minStep, math.Min(maxStep, h*factor))
	}

	if !reachedMuzzle {
		return domain.Run{}, fmt.Errorf("Снаряд не досяг дульного зрізу за %d кроків інтегрування; перевірте масу заряду, тиск форсування та геометрію ствола", maxSteps)
	}
	if len(rawPoints) < 2 {
		return domain.Run{}, fmt.Errorf("Занадто мало точок інтегрування")
	}

	lastL := y[5]
	lastV := y[4]
	lastT := t
	pd := y[0]
	finalPsi := rawPoints[len(rawPoints)-1].psi
	heatLossPct := y[3] / ze

	// 4. Downsample to at most 501 strictly increasing points, preserving the exact peak point.
	targetSamples := 501
	if len(rawPoints) < targetSamples {
		targetSamples = len(rawPoints)
	}
	sampled := make([]point, targetSamples)
	for i := 0; i < targetSamples; i++ {
		idx := int(float64(i) * float64(len(rawPoints)-1) / float64(targetSamples-1))
		sampled[i] = rawPoints[idx]
	}
	if peakPt.t > sampled[0].t && peakPt.t < sampled[len(sampled)-1].t {
		nearest := 1
		bestDist := math.Abs(sampled[1].t - peakPt.t)
		for i := 2; i < len(sampled)-1; i++ {
			if d := math.Abs(sampled[i].t - peakPt.t); d < bestDist {
				bestDist = d
				nearest = i
			}
		}
		if peakPt.t > sampled[nearest-1].t && peakPt.t < sampled[nearest+1].t {
			sampled[nearest] = peakPt
		}
	}

	times := make([]float64, targetSamples)
	seriesP := make([]float64, targetSamples)
	seriesT := make([]float64, targetSamples)
	seriesV := make([]float64, targetSamples)
	seriesL := make([]float64, targetSamples)
	seriesPsi := make([]float64, targetSamples)
	seriesG := make([]float64, targetSamples)
	seriesE := make([]float64, targetSamples)
	seriesZ := make([]float64, targetSamples)

	for i, pt := range sampled {
		times[i] = pt.t
		seriesP[i] = pt.p
		seriesT[i] = pt.ts
		seriesV[i] = pt.v
		seriesL[i] = pt.l
		seriesPsi[i] = pt.psi
		seriesG[i] = pt.g
		seriesE[i] = pt.e * 1000.0
		seriesZ[i] = pt.e / bp.svod
	}
	times[0] = 0.0

	// 5. Build series with historical reference values
	refP := bp.pmax / 1e6
	refT := tgor
	refV := bp.vdz
	refL := ld
	refPsi := 1.0
	refG := gmax

	chart := domain.ChartData{
		Time: times,
		Series: []domain.Series{
			{ID: domain.SeriesID(domain.ModePreparation, 0), Reference: &refP, Name: "Тиск P", Unit: "МПа", Values: seriesP},
			{ID: domain.SeriesID(domain.ModePreparation, 1), Reference: &refT, Name: "Температура T", Unit: "К", Values: seriesT},
			{ID: domain.SeriesID(domain.ModePreparation, 2), Reference: &refV, Name: "Швидкість V", Unit: "м/с", Values: seriesV},
			{ID: domain.SeriesID(domain.ModePreparation, 3), Reference: &refL, Name: "Переміщення L", Unit: "м", Values: seriesL},
			{ID: domain.SeriesID(domain.ModePreparation, 4), Reference: &refPsi, Name: "Частка згорілого Ψ", Unit: "частка", Values: seriesPsi},
			{ID: domain.SeriesID(domain.ModePreparation, 5), Reference: &refG, Name: "Газоприплив G", Unit: "кг/с", Values: seriesG},
		},
		Aux: []domain.Series{
			{ID: domain.SeriesID(domain.ModePreparation, 6), Name: "Товщина згорілого шару E", Unit: "мм", Values: seriesE},
			{ID: domain.SeriesID(domain.ModePreparation, 7), Name: "Відносна товщина Z", Unit: "частка", Values: seriesZ},
		},
	}

	// 6. Optional barrel mass estimation (Lame formulas from BAS lines 175-188 using actual lMax)
	var warnings []string
	var barrelMass *float64
	if bp.hasBarrelMass {
		s3 := 3.0 * bp.sigmaE
		pi4 := math.Pi / 4.0
		denomK := s3 - 4.0*bp.nk*pMax
		denomC := s3 - 4.0*bp.nc*pMax
		denomD := s3 - 4.0*bp.nd*pd
		if denomK <= 0 || denomC <= 0 || denomD <= 0 {
			warnings = append(warnings, "Недостатня міцність сталі (SIGMAE) для розрахунку маси ствола за формулами Ламе.")
		} else {
			lm := math.Max(0.0, math.Min(ld, lMax))
			dkn := bp.d * math.Sqrt(bp.hi) * math.Sqrt((s3+2.0*bp.nk*pMax)/denomK)
			vmk := pi4 * (dkn*dkn - bp.d*bp.d*bp.hi) * lkam

			dcn := bp.d * math.Sqrt((s3+2.0*bp.nc*pMax)/denomC)
			vconc := pi4 * lm * (dkn*dkn + dcn*dcn + dkn*dcn) / 3.0
			vmc := vconc - pi4*bp.d*bp.d*lm

			ddn := bp.d * math.Sqrt((s3+2.0*bp.nd*pd)/denomD)
			vkond := pi4 * (ld - lm) * (dcn*dcn + ddn*ddn + dcn*ddn) / 3.0
			vmd := vkond - pi4*bp.d*bp.d*(ld-lm)

			summaVol := vmk + vmc + vmd
			if summaVol > 0 {
				barrelMass = ptrFloat(bp.ksogl * 7600.0 * summaVol)
			}
		}
	}

	var etak float64
	if kg {
		etak = lkg / ld
	} else {
		etak = 1.0
		warnings = append(warnings, fmt.Sprintf("Заряд не згорів повністю до вильоту снаряда (Ψ = %.4f).", finalPsi))
	}

	// Extra metrics mirror the legacy DIPLOM.BAS result screen (Pd, TPmax,
	// Delta, Lkan, Lm, Lad, Kisp, Kzar, dv, Qpot).
	ed := bp.q * lastV * lastV / 2.0
	kzar := 0.0
	if pMax > 0 && ld > 0 && s > 0 {
		kzar = ed * fi / pMax / ld / s
	}
	dv := (lastV - bp.vdz) / bp.vdz * 100.0

	summary := &domain.BallisticsSummary{
		MaxPressure:       pMax / 1e6,
		MuzzleVelocity:    lastV,
		MuzzleTime:        lastT,
		BarrelTravel:      lastL,
		BurntFraction:     etak,
		ChamberVolume:     bp.w0,
		ChargeMass:        bp.omega,
		BarrelMass:        barrelMass,
		MuzzlePressure:    ptrFloat(pd / 1e6),
		MaxPressureTime:   ptrFloat(tMax),
		ChargeDensity:     ptrFloat(bp.omega / bp.w0),
		ChamberLength:     ptrFloat(lkam),
		PeakTravel:        ptrFloat(lMax),
		ExpansionRatio:    ptrFloat(lad),
		Kisp:              ptrFloat(ed / bp.omega / 1e6),
		Kzar:              ptrFloat(kzar),
		VelocityDeviation: ptrFloat(dv),
		HeatLossPercent:   ptrFloat(heatLossPct),
		FinalPsi:          ptrFloat(finalPsi),
		Warnings:          warnings,
	}

	run := domain.Run{
		Mode:          domain.ModePreparation,
		Snapshot:      domain.Parameters{Preparation: &input},
		ResultVersion: domain.BallisticsVersion,
		Summary: domain.Summary{
			Kind:       "BALLISTICS",
			Samples:    targetSamples,
			Duration:   lastT,
			Ballistics: summary,
		},
		Chart: chart,
	}

	if err := run.Validate(); err != nil {
		return domain.Run{}, fmt.Errorf("Некоректний балістичний результат: %w", err)
	}

	return run, nil
}
