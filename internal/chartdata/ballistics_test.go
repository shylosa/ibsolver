package chartdata

import (
	"context"
	"math"
	"strings"
	"testing"

	"ibsolver/internal/domain"
)

func fptr(v float64) *float64 { return &v }
func iptr(v int) *int         { return &v }

// sample2A65Inputs returns the explicit 2A65 (152.4 mm) input set from 2A65.BAS
// without optional barrel-mass strength parameters.
func sample2A65Inputs() domain.PreparationInputs {
	return domain.PreparationInputs{
		Pmax:  fptr(270e6),
		Vd:    fptr(810.0),
		D:     fptr(0.1524),
		Q:     fptr(43.6),
		Ns:    fptr(0.82),
		Hi:    fptr(1.285),
		Af:    fptr(1.06),
		Pfor:  fptr(25e6),
		Lc:    fptr(6.275),
		Kt:    fptr(1.8e-3),
		Tn:    fptr(15.0),
		Forma: iptr(6),
		Omega: fptr(11.64),
		W0:    fptr(0.0171),
		Ro:    fptr(1620.0),
		Tg15:  fptr(2700.0),
		Ku1:   fptr(0.0),
		F1:    fptr(1e6),
		U15:   fptr(0.65e-9),
		Svod:  fptr(0.0012),
		Pvos:  fptr(10e6),
		Tvos:  fptr(1600.0),
	}
}

func TestBallistics_2A65ReferenceAccuracy(t *testing.T) {
	run, err := Ballistics(context.Background(), sample2A65Inputs())
	if err != nil {
		t.Fatalf("Ballistics failed: %v", err)
	}
	if err := run.Validate(); err != nil {
		t.Fatalf("Run validation failed: %v", err)
	}
	if run.Summary.Kind != "BALLISTICS" {
		t.Fatalf("Expected kind BALLISTICS, got %s", run.Summary.Kind)
	}
	if len(run.Chart.Series) != 6 {
		t.Fatalf("Expected 6 series, got %d", len(run.Chart.Series))
	}

	s := run.Summary.Ballistics
	if s == nil {
		t.Fatal("Expected BallisticsSummary, got nil")
	}
	if s.BarrelMass != nil {
		t.Fatalf("Expected nil BarrelMass when strength parameters are omitted, got %g", *s.BarrelMass)
	}
	if len(s.Warnings) != 0 {
		t.Fatalf("Expected no warnings for 2A65, got %v", s.Warnings)
	}

	// Compare against converged ODE reference (2A65.BAS / 2A65NEW.CSV) within 0.1%.
	assertNear := func(name string, got, want, relTol float64) {
		t.Helper()
		if d := math.Abs(got-want) / math.Abs(want); d > relTol {
			t.Errorf("%s = %.6g, want %.6g (rel diff %.5f > %.5f)", name, got, want, d, relTol)
		}
	}
	assertNear("MaxPressure MPa", s.MaxPressure, 256.0312, 1e-3)
	assertNear("MuzzleVelocity m/s", s.MuzzleVelocity, 808.6709, 1e-3)
	assertNear("MuzzleTime s", s.MuzzleTime, 15.23005e-3, 1e-3)
	assertNear("MuzzlePressure MPa", *s.MuzzlePressure, 72.7856, 1e-3)
	assertNear("MaxPressureTime s", *s.MaxPressureTime, 6.96615e-3, 1e-3)
	assertNear("BarrelTravel m", s.BarrelTravel, 5.57627, 1e-5)
	assertNear("ETAk", s.BurntFraction, 3.28452/5.57627, 1e-3)
	if s.HeatLossPercent == nil || *s.HeatLossPercent <= 0 {
		t.Fatalf("Expected positive HeatLossPercent, got %v", s.HeatLossPercent)
	}
	if s.FinalPsi == nil || math.Abs(*s.FinalPsi-1.0) > 1e-6 {
		t.Fatalf("Expected FinalPsi=1.0, got %v", s.FinalPsi)
	}

	// Verify chart series invariants: strictly increasing time, finite, non-negative P,
	// and exact peak pressure preserved in seriesP.
	chartPeakP := 0.0
	for i, tm := range run.Chart.Time {
		if math.IsNaN(tm) || math.IsInf(tm, 0) {
			t.Fatalf("Non-finite time at %d", i)
		}
		if i > 0 && tm <= run.Chart.Time[i-1] {
			t.Fatalf("Time not strictly increasing at %d: %g <= %g", i, tm, run.Chart.Time[i-1])
		}
		for sIdx, ser := range run.Chart.Series {
			val := ser.Values[i]
			if math.IsNaN(val) || math.IsInf(val, 0) {
				t.Fatalf("Non-finite value in series %s at %d", ser.Name, i)
			}
			if sIdx == 0 {
				if val < 0 {
					t.Errorf("Negative pressure at %d: %g", i, val)
				}
				if val > chartPeakP {
					chartPeakP = val
				}
			}
		}
	}
	assertNear("Chart Peak Pressure MPa", chartPeakP, s.MaxPressure, 1e-4)

	// Aux series E (mm) and Z (relative burnt thickness) must start at 0 and be non-decreasing.
	if len(run.Chart.Aux) != 2 {
		t.Fatalf("Expected 2 aux series (E, Z), got %d", len(run.Chart.Aux))
	}
	for _, aux := range run.Chart.Aux {
		if len(aux.Values) != len(run.Chart.Time) {
			t.Fatalf("Aux series %s length mismatch", aux.ID)
		}
		for i, val := range aux.Values {
			if math.IsNaN(val) || math.IsInf(val, 0) || val < 0 {
				t.Fatalf("Invalid aux value in %s at %d: %g", aux.ID, i, val)
			}
			if i > 0 && val+1e-12 < aux.Values[i-1] {
				t.Fatalf("Aux series %s decreased at %d: %g -> %g", aux.ID, i, aux.Values[i-1], val)
			}
		}
	}
	if run.Chart.Aux[0].Values[0] != 0 || run.Chart.Aux[1].Values[0] != 0 {
		t.Fatalf("Aux series must start at zero, got %g and %g", run.Chart.Aux[0].Values[0], run.Chart.Aux[1].Values[0])
	}
}

func TestBallistics_RejectsMissingOrInvalidInputs(t *testing.T) {
	// Empty input must fail explicitly — no silent 2A65 fallback.
	if _, err := Ballistics(context.Background(), domain.PreparationInputs{}); err == nil {
		t.Fatal("Expected error for empty PreparationInputs, got nil")
	}

	// Missing one required field.
	missingOmega := sample2A65Inputs()
	missingOmega.Omega = nil
	if _, err := Ballistics(context.Background(), missingOmega); err == nil || !strings.Contains(err.Error(), "OMEGA") {
		t.Fatalf("Expected error mentioning OMEGA, got: %v", err)
	}

	// Non-positive strictly positive field.
	zeroD := sample2A65Inputs()
	zeroD.D = fptr(0)
	if _, err := Ballistics(context.Background(), zeroD); err == nil || !strings.Contains(err.Error(), "D") {
		t.Fatalf("Expected error for D=0, got: %v", err)
	}

	// Negative non-negative field.
	negPfor := sample2A65Inputs()
	negPfor.Pfor = fptr(-1e6)
	if _, err := Ballistics(context.Background(), negPfor); err == nil || !strings.Contains(err.Error(), "PFOR") {
		t.Fatalf("Expected error for negative PFOR, got: %v", err)
	}

	// Chamber longer than barrel (lkam >= ls).
	shortBarrel := sample2A65Inputs()
	shortBarrel.Lc = fptr(0.2)
	if _, err := Ballistics(context.Background(), shortBarrel); err == nil || !strings.Contains(err.Error(), "Lkam") {
		t.Fatalf("Expected error for Lkam >= LS, got: %v", err)
	}

	// Powder solid volume >= chamber volume (omega/ro >= w0).
	tinyChamber := sample2A65Inputs()
	tinyChamber.W0 = fptr(0.005)
	if _, err := Ballistics(context.Background(), tinyChamber); err == nil || !strings.Contains(err.Error(), "W0") {
		t.Fatalf("Expected error for OMEGA/RO >= W0, got: %v", err)
	}

	// Temperature correction denominator <= 0.
	extremeTemp := sample2A65Inputs()
	extremeTemp.Tn = fptr(600.0)
	if _, err := Ballistics(context.Background(), extremeTemp); err == nil {
		t.Fatal("Expected error for 1 - KT*(TN-15) <= 0, got nil")
	}

	// Partial optional barrel-mass parameters must fail explicitly.
	partialStrength := sample2A65Inputs()
	partialStrength.SigmaE = fptr(900e6)
	if _, err := Ballistics(context.Background(), partialStrength); err == nil || !strings.Contains(err.Error(), "NK") {
		t.Fatalf("Expected error for partial barrel-mass params, got: %v", err)
	}

	// Physically valid zeros (Pfor=0, Kt=0, Ku1=0) and cold temperature (Tn=-40) must succeed.
	validEdge := sample2A65Inputs()
	validEdge.Pfor = fptr(0)
	validEdge.Kt = fptr(0)
	validEdge.Ku1 = fptr(0)
	validEdge.Tn = fptr(-40)
	if _, err := Ballistics(context.Background(), validEdge); err != nil {
		t.Fatalf("Expected valid edge case (Pfor=0, Kt=0, Tn=-40) to succeed, got: %v", err)
	}
}

// TestBallistics_AllGrainForms verifies forms 1..7 and catches the historical
// FORMA=7 missing-FAZA2 regression (which produced 5085 MPa instead of 150 MPa
// and negative initial burnt fraction psi = -0.203).
func TestBallistics_AllGrainForms(t *testing.T) {
	for form := 1; form <= 7; form++ {
		in := sample2A65Inputs()
		in.Forma = iptr(form)
		run, err := Ballistics(context.Background(), in)
		if err != nil {
			t.Fatalf("FORMA=%d failed: %v", form, err)
		}
		psiSeries := run.Chart.Series[4].Values
		if psiSeries[0] != 0 {
			t.Errorf("FORMA=%d: initial PSI = %g, want 0", form, psiSeries[0])
		}
		for i, v := range psiSeries {
			if v < 0 || v > 1.000001 {
				t.Fatalf("FORMA=%d: PSI out of [0,1] at %d: %g", form, i, v)
			}
		}
		if form == 7 {
			s := run.Summary.Ballistics
			if math.Abs(s.MaxPressure-150.10)/150.10 > 0.01 {
				t.Fatalf("FORMA=7 MaxPressure = %.4g MPa, want ~150.1 MPa", s.MaxPressure)
			}
			if math.Abs(s.MuzzleVelocity-652.70)/652.70 > 0.01 {
				t.Fatalf("FORMA=7 MuzzleVelocity = %.4g m/s, want ~652.7 m/s", s.MuzzleVelocity)
			}
			// With 2A65 svod=1.2 mm, FORMA=7 (ek = 1.532*svod) does not burn out before muzzle exit.
			if s.BurntFraction != 1.0 {
				t.Errorf("FORMA=7 incomplete burnout: ETAk = %g, want 1.0", s.BurntFraction)
			}
			if len(s.Warnings) == 0 || !strings.Contains(s.Warnings[0], "не згорів") {
				t.Errorf("FORMA=7 incomplete burnout: expected warning, got %v", s.Warnings)
			}
			if s.FinalPsi == nil || *s.FinalPsi >= 1.0 {
				t.Errorf("FORMA=7 incomplete burnout: expected FinalPsi < 1, got %v", s.FinalPsi)
			}
		}
	}

	// FORMA=7 with thinner web (svod=0.0007 m) must cross both Phase 1->2 (z=1)
	// and complete burnout (z=1.532) before muzzle exit cleanly.
	f7Complete := sample2A65Inputs()
	f7Complete.Forma = iptr(7)
	f7Complete.Svod = fptr(0.0007)
	run, err := Ballistics(context.Background(), f7Complete)
	if err != nil {
		t.Fatalf("FORMA=7 complete burnout failed: %v", err)
	}
	s := run.Summary.Ballistics
	if s.BurntFraction <= 0 || s.BurntFraction >= 1.0 {
		t.Fatalf("FORMA=7 complete burnout: expected 0 < ETAk < 1, got %g", s.BurntFraction)
	}
	if len(s.Warnings) != 0 {
		t.Fatalf("FORMA=7 complete burnout: unexpected warnings %v", s.Warnings)
	}
	zEnd := run.Chart.Aux[1].Values[len(run.Chart.Aux[1].Values)-1]
	if math.Abs(zEnd-1.532) > 1e-4 {
		t.Fatalf("FORMA=7 complete burnout: final Z = %g, want 1.532", zEnd)
	}
}

// TestBallistics_OZVB3sFastPowderAccuracy checks adaptive RK45 accuracy on the
// fast small-arms powder from OZVB_3s.bas (7.62 mm, svod=0.03 mm, burn ~0.09 ms),
// where fixed-step dt=1e-6 RK4 produced >2.3% Pmax and >5.6% Lkg errors.
func TestBallistics_OZVB3sFastPowderAccuracy(t *testing.T) {
	in := domain.PreparationInputs{
		Pmax:  fptr(400e6),
		Vd:    fptr(830.0),
		D:     fptr(7.62e-3),
		Q:     fptr(9.6e-3),
		Ns:    fptr(0.82),
		Hi:    fptr(2.2),
		Af:    fptr(1.1),
		Pfor:  fptr(30e6),
		Lc:    fptr(0.415 * 4.1),
		Kt:    fptr(1.8e-3),
		Tn:    fptr(15.0),
		Forma: iptr(3),
		Omega: fptr(2.295e-3),
		W0:    fptr(4.2e-6),
		Ro:    fptr(1600.0),
		Tg15:  fptr(2900.0),
		Ku1:   fptr(0.0),
		F1:    fptr(1e6),
		U15:   fptr(0.85e-9),
		Svod:  fptr(0.03 / 2000.0),
		Pvos:  fptr(5e6),
		Tvos:  fptr(1600.0),
	}
	run, err := Ballistics(context.Background(), in)
	if err != nil {
		t.Fatalf("OZVB_3s failed: %v", err)
	}
	s := run.Summary.Ballistics
	if d := math.Abs(s.MaxPressure-1124.39) / 1124.39; d > 2e-3 {
		t.Errorf("OZVB_3s Pmax = %.4f MPa, want ~1124.39 MPa (rel diff %.4f)", s.MaxPressure, d)
	}
	if d := math.Abs(s.MuzzleVelocity-985.05) / 985.05; d > 2e-3 {
		t.Errorf("OZVB_3s Vd = %.4f m/s, want ~985.05 m/s (rel diff %.4f)", s.MuzzleVelocity, d)
	}
}

func TestBallistics_BarrelMassUsesActualPeakTravel(t *testing.T) {
	in := sample2A65Inputs()
	in.SigmaE = fptr(900e6)
	in.Nk = fptr(1.4)
	in.Nc = fptr(1.2)
	in.Nd = fptr(1.9)
	in.Ksogl = fptr(2.4)

	run, err := Ballistics(context.Background(), in)
	if err != nil {
		t.Fatalf("Ballistics with strength params failed: %v", err)
	}
	s := run.Summary.Ballistics
	if s.BarrelMass == nil || *s.BarrelMass <= 0 {
		t.Fatalf("Expected positive BarrelMass, got %v", s.BarrelMass)
	}

	// Recompute expected Lame barrel mass independently using actual PeakTravel (lMax).
	d := *in.D
	hi := *in.Hi
	s3 := 3.0 * (*in.SigmaE)
	pi4 := math.Pi / 4.0
	pMax := s.MaxPressure * 1e6
	pd := (*s.MuzzlePressure) * 1e6
	lkam := *s.ChamberLength
	ld := s.BarrelTravel
	lm := *s.PeakTravel
	dkn := d * math.Sqrt(hi) * math.Sqrt((s3+2**in.Nk*pMax)/(s3-4**in.Nk*pMax))
	vmk := pi4 * (dkn*dkn - d*d*hi) * lkam
	dcn := d * math.Sqrt((s3+2**in.Nc*pMax)/(s3-4**in.Nc*pMax))
	vmc := pi4*lm*(dkn*dkn+dcn*dcn+dkn*dcn)/3.0 - pi4*d*d*lm
	ddn := d * math.Sqrt((s3+2**in.Nd*pd)/(s3-4**in.Nd*pd))
	vmd := pi4*(ld-lm)*(dcn*dcn+ddn*ddn+dcn*ddn)/3.0 - pi4*d*d*(ld-lm)
	wantMass := *in.Ksogl * 7600.0 * (vmk + vmc + vmd)

	if math.Abs(*s.BarrelMass-wantMass)/wantMass > 1e-6 {
		t.Fatalf("BarrelMass = %.6f kg, want %.6f kg (using actual lMax=%.4f m)", *s.BarrelMass, wantMass, lm)
	}

	// Insufficient steel yield strength must emit a warning and leave BarrelMass nil (no 1e7 clamp).
	weak := in
	weak.SigmaE = fptr(200e6)
	weakRun, err := Ballistics(context.Background(), weak)
	if err != nil {
		t.Fatalf("Ballistics with low SigmaE failed: %v", err)
	}
	if weakRun.Summary.Ballistics.BarrelMass != nil {
		t.Fatalf("Expected nil BarrelMass for insufficient SigmaE, got %g", *weakRun.Summary.Ballistics.BarrelMass)
	}
	if len(weakRun.Summary.Ballistics.Warnings) == 0 || !strings.Contains(weakRun.Summary.Ballistics.Warnings[0], "SIGMAE") {
		t.Fatalf("Expected SIGMAE warning, got %v", weakRun.Summary.Ballistics.Warnings)
	}
}

func TestBallistics_BurnoutBelowPforReturnsError(t *testing.T) {
	in := sample2A65Inputs()
	// Closed-chamber pressure for 2A65 is ~1926 MPa; Pfor=3000 MPa guarantees
	// the charge burns out completely without moving the projectile.
	in.Pfor = fptr(3000e6)
	_, err := Ballistics(context.Background(), in)
	if err == nil || !strings.Contains(err.Error(), "PFOR") {
		t.Fatalf("Expected explicit error when pressure stays below PFOR, got: %v", err)
	}
}

func TestBallistics_ContextCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := Ballistics(ctx, sample2A65Inputs())
	if err == nil {
		t.Fatal("Expected cancellation error, got nil")
	}
}

// TestBallistics_RPK74LegacyMetrics checks the extra summary metrics against
// the historical DIPLOM.BAS RPK-74 screen (refs/DIPLOM.BAS lines 70-105):
// Pd=116.1 MPa, TPmax=0.55 ms, Delta=839.8 kg/m^3, Lkan=42.35 mm, Lm=49.22 mm,
// Lad=3.50, Kisp=0.866 MJ/kg, Kzar=0.606, dv=10.07 %.
func TestBallistics_RPK74LegacyMetrics(t *testing.T) {
	input := domain.PreparationInputs{
		Pmax: fptr(440e6), Vd: fptr(960), D: fptr(5.45e-3), Q: fptr(3.4e-3), Ns: fptr(0.83),
		Hi: fptr(2.5), Pfor: fptr(45e6), Af: fptr(1.1), Lc: fptr(0.413),
		Kt: fptr(1.8e-3), Tn: fptr(15), Forma: iptr(4), Omega: fptr(2.192e-3), W0: fptr(2.61e-6),
		Ro: fptr(1600), Tg15: fptr(2900), Ku1: fptr(0), F1: fptr(0.87e6), U15: fptr(1.11e-9),
		Svod: fptr(0.37 / 2000), Pvos: fptr(5e6), Tvos: fptr(1600),
	}
	run, err := Ballistics(context.Background(), input)
	if err != nil {
		t.Fatalf("Ballistics failed: %v", err)
	}
	if err := run.Validate(); err != nil {
		t.Fatalf("Run validation failed: %v", err)
	}
	s := run.Summary.Ballistics
	if s.BarrelMass != nil {
		t.Fatalf("Expected nil BarrelMass when strength params omitted, got %g", *s.BarrelMass)
	}
	const tol = 0.015
	check := func(name string, got *float64, want float64) {
		t.Helper()
		if got == nil {
			t.Errorf("%s: nil, want %.6g", name, want)
			return
		}
		if d := math.Abs(*got-want) / math.Abs(want); d > tol {
			t.Errorf("%s = %.6g, want %.6g (rel diff %.3f)", name, *got, want, d)
		}
	}
	check("MuzzlePressure(Pd) MPa", s.MuzzlePressure, 116.1)
	check("MaxPressureTime(TPmax) s", s.MaxPressureTime, 0.55e-3)
	check("ChargeDensity(Delta)", s.ChargeDensity, 839.8)
	check("ChamberLength(Lkan) m", s.ChamberLength, 42.35e-3)
	check("PeakTravel(Lm) m", s.PeakTravel, 49.22e-3)
	check("ExpansionRatio(Lad)", s.ExpansionRatio, 3.50)
	check("Kisp MJ/kg", s.Kisp, 0.866)
	check("Kzar", s.Kzar, 0.606)
	check("VelocityDeviation(dv) %", s.VelocityDeviation, 10.07)
}

func TestBallistics_UsesPreparationOverrides(t *testing.T) {
	base, err := Ballistics(context.Background(), sample2A65Inputs())
	if err != nil {
		t.Fatalf("base calculation: %v", err)
	}
	override := sample2A65Inputs()
	override.Omega = fptr(10.0)
	changed, err := Ballistics(context.Background(), override)
	if err != nil {
		t.Fatalf("override calculation: %v", err)
	}
	if base.Summary.Ballistics == nil || changed.Summary.Ballistics == nil {
		t.Fatal("missing ballistics summary")
	}
	if changed.Summary.Ballistics.ChargeMass != 10.0 {
		t.Fatalf("changed charge mass not reflected: expected=10 changed=%g",
			changed.Summary.Ballistics.ChargeMass)
	}
	if changed.Summary.Ballistics.MuzzleVelocity >= base.Summary.Ballistics.MuzzleVelocity {
		t.Fatalf("smaller charge mass should reduce muzzle velocity: base=%g changed=%g",
			base.Summary.Ballistics.MuzzleVelocity, changed.Summary.Ballistics.MuzzleVelocity)
	}
}
