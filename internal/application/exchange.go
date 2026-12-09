package application

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"unicode/utf8"

	"ibsolver/internal/domain"
)

const MaxConfigurationBytes = 1 << 20

type configurationFile struct {
	Format     string            `json:"format"`
	Version    int               `json:"version"`
	Name       string            `json:"name"`
	Mode       domain.Mode       `json:"mode"`
	Parameters domain.Parameters `json:"parameters"`
}

func validateExchange(c domain.Configuration) error {
	if err := c.Validate(); err != nil {
		return err
	}
	if c.Parameters.Oscillator != nil {
		if err := c.Parameters.Oscillator.Validate(); err != nil {
			return err
		}
	}
	if c.Parameters.Preparation != nil {
		return c.Parameters.Preparation.Validate()
	}
	return nil
}

func (s *Service) ExportConfiguration(id int64) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	state, err := s.store.Load()
	if err != nil {
		return nil, err
	}
	if state.Active.ID != id {
		return nil, fmt.Errorf("Активна конфігурація змінилася")
	}
	c := state.Active
	if err := validateExchange(c); err != nil {
		return nil, err
	}
	version := 1
	if c.Parameters.Preparation != nil || c.Parameters.PreparationWorkbook != nil {
		version = 2
	}
	return json.MarshalIndent(configurationFile{"ibsolver-configuration", version, c.Name, c.Mode, c.Parameters}, "", "  ")
}

func (s *Service) ImportConfiguration(data []byte) (domain.State, error) {
	if len(data) > MaxConfigurationBytes {
		return domain.State{}, fmt.Errorf("Файл конфігурації перевищує 1 МіБ")
	}
	if !utf8.Valid(data) {
		return domain.State{}, fmt.Errorf("Файл має бути у UTF-8")
	}
	var f configurationFile
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&f); err != nil {
		return domain.State{}, fmt.Errorf("Некоректний JSON конфігурації: %w", err)
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return domain.State{}, fmt.Errorf("Очікується один JSON-об’єкт")
	}
	if f.Format != "ibsolver-configuration" || (f.Version != 1 && f.Version != 2) ||
		(f.Version == 1 && (f.Parameters.Preparation != nil || f.Parameters.PreparationWorkbook != nil)) {
		return domain.State{}, fmt.Errorf("Непідтримуваний формат або версія конфігурації")
	}
	// Require complete typed objects; JSON null must not silently become numeric zero.
	if err := completeConfigurationJSON(data); err != nil {
		return domain.State{}, err
	}
	c := domain.Configuration{Name: f.Name, Mode: f.Mode, Parameters: f.Parameters}
	if err := validateExchange(c); err != nil {
		return domain.State{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	state, err := s.store.Load()
	if err != nil {
		return state, err
	}
	if _, err = s.store.SaveConfiguration(c, state.Settings); err != nil {
		return state, err
	}
	return s.store.Load()
}

func completeConfigurationJSON(data []byte) error {
	var object map[string]json.RawMessage
	if err := json.Unmarshal(data, &object); err != nil {
		return err
	}
	for _, key := range []string{"format", "version", "name", "mode", "parameters"} {
		if len(object[key]) == 0 || bytes.Equal(bytes.TrimSpace(object[key]), []byte("null")) {
			return fmt.Errorf("Відсутнє значення: %s", key)
		}
	}
	var parameters map[string]json.RawMessage
	if err := json.Unmarshal(object["parameters"], &parameters); err != nil {
		return err
	}
	for mode, raw := range parameters {
		var template []byte
		if mode == "preparation" {
			if err := validateNullableNumbers(raw, []string{"d", "q", "vd", "lc", "ns", "f1", "af"}, []string{
				"pmax", "hi", "pfor", "kt", "tn", "omega", "w0", "ro", "tg15",
				"ku1", "u15", "svod", "pvos", "tvos", "sigmaE", "nk", "nc", "nd", "ksogl",
			}); err != nil {
				return err
			}
			continue
		} else if mode == "preparationWorkbook" {
			if err := validateNullableNumbers(raw, []string{"d", "q", "vd", "lc", "ns", "f1", "af"}, nil); err != nil {
				return err
			}
			continue
		} else if mode == "oscillator" {
			template, _ = json.Marshal(domain.DefaultNumerical())
		} else {
			return fmt.Errorf("Невідомий режим у файлі конфігурації: %s", mode)
		}
		if err := requireJSONFields(raw, template); err != nil {
			return err
		}
	}
	return nil
}

func validateNullableNumbers(raw []byte, requiredKeys, optionalKeys []string) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	check := func(key string, required bool) error {
		if len(fields[key]) == 0 {
			if required {
				return fmt.Errorf("Відсутній параметр: %s", key)
			}
			return nil
		}
		text := strings.TrimSpace(string(fields[key]))
		if text != "null" {
			n, err := strconv.ParseFloat(text, 64)
			if err != nil || decimalUnderflow(text, n) {
				return fmt.Errorf("Число поза діапазоном binary64: %s", key)
			}
		}
		return nil
	}
	for _, key := range requiredKeys {
		if err := check(key, true); err != nil {
			return err
		}
	}
	for _, key := range optionalKeys {
		if err := check(key, false); err != nil {
			return err
		}
	}
	return nil
}

func requireJSONFields(raw, template []byte) error {
	var actual, expected map[string]json.RawMessage
	if err := json.Unmarshal(raw, &actual); err != nil {
		return err
	}
	if err := json.Unmarshal(template, &expected); err != nil {
		return err
	}
	for key, shape := range expected {
		value := bytes.TrimSpace(actual[key])
		if len(value) == 0 || bytes.Equal(value, []byte("null")) {
			return fmt.Errorf("Відсутній параметр: %s", key)
		}
		if shape[0] == '{' {
			if err := requireJSONFields(value, shape); err != nil {
				return err
			}
		}
	}
	return nil
}

// ExportCSV reads the saved run, independent of current inputs and display settings.
func (s *Service) ExportCSV(id int64) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	state, err := s.store.Load()
	if err != nil {
		return nil, err
	}
	if state.Active.ID != id || state.Run == nil {
		return nil, fmt.Errorf("Немає збереженого запуску для експорту")
	}
	return exportRunCSV(*state.Run)
}

func exportRunCSV(run domain.Run) ([]byte, error) {
	if run.ResultVersion == domain.WorkbookVersion {
		return nil, fmt.Errorf("Запуск підготовчих даних не має часових рядів для експорту CSV")
	}
	if run.Mode != domain.ModePreparation {
		return exportChartCSV(run.Chart)
	}
	return exportBallisticsCSV(run.Chart)
}

func exportBallisticsCSV(d domain.ChartData) ([]byte, error) {
	if err := d.Validate(); err != nil {
		return nil, err
	}
	// Column order, units and numeric formats follow the legacy BAS export,
	// e.g. D:\go\ibsolver-refs\2A65.CSV. Stored pressure is MPa, exported in Pa.
	ordered := []struct {
		id     string
		header string
		scale  float64
		format string
	}{
		{domain.SeriesID(domain.ModePreparation, 0), "P_Pa", 1e6, "%.1f"},
		{domain.SeriesID(domain.ModePreparation, 1), "T_K", 1, "%.1f"},
		{domain.SeriesID(domain.ModePreparation, 6), "E_mm", 1, "%.9f"},
		{domain.SeriesID(domain.ModePreparation, 7), "Z", 1, "%.9f"},
		{domain.SeriesID(domain.ModePreparation, 4), "PSI", 1, "%.9f"},
		{domain.SeriesID(domain.ModePreparation, 2), "V_m_s", 1, "%.4f"},
		{domain.SeriesID(domain.ModePreparation, 3), "L_m", 1, "%.5f"},
		{domain.SeriesID(domain.ModePreparation, 5), "G_kg_s", 1, "%.4f"},
	}
	seriesByID := make(map[string]domain.Series, len(d.Series)+len(d.Aux))
	for _, series := range d.Series {
		seriesByID[series.ID] = series
	}
	for _, series := range d.Aux {
		seriesByID[series.ID] = series
	}
	var output bytes.Buffer
	writer := csv.NewWriter(&output)
	header := make([]string, len(ordered)+1)
	header[0] = "t_ms"
	series := make([]domain.Series, len(ordered))
	for i, item := range ordered {
		value, ok := seriesByID[item.id]
		if !ok {
			return nil, fmt.Errorf("Відсутній балістичний ряд для CSV: %s; виконайте розрахунок", item.id)
		}
		header[i+1] = item.header
		series[i] = value
	}
	if err := writer.Write(header); err != nil {
		return nil, err
	}
	row := make([]string, len(header))
	for i, time := range d.Time {
		timeMS := time * 1000
		if math.IsNaN(timeMS) || math.IsInf(timeMS, 0) {
			return nil, fmt.Errorf("Час поза діапазоном мілісекунд у рядку %d", i+2)
		}
		row[0] = fmt.Sprintf("%.6f", timeMS)
		for j, item := range ordered {
			row[j+1] = fmt.Sprintf(item.format, series[j].Values[i]*item.scale)
		}
		if err := writer.Write(row); err != nil {
			return nil, err
		}
	}
	writer.Flush()
	return output.Bytes(), writer.Error()
}

func exportChartCSV(d domain.ChartData) ([]byte, error) {
	if err := d.Validate(); err != nil {
		return nil, err
	}
	var output bytes.Buffer
	writer := csv.NewWriter(&output)
	row := make([]string, len(d.Series)+1)
	row[0] = "Час [с]"
	for i, series := range d.Series {
		row[i+1] = series.Name + " [" + series.Unit + "]"
	}
	if err := writer.Write(row); err != nil {
		return nil, err
	}
	for i, t := range d.Time {
		row[0] = strconv.FormatFloat(t, 'g', -1, 64)
		for j, series := range d.Series {
			row[j+1] = strconv.FormatFloat(series.Values[i], 'g', -1, 64)
		}
		if err := writer.Write(row); err != nil {
			return nil, err
		}
	}
	writer.Flush()
	return output.Bytes(), writer.Error()
}

// ReadSeriesCSV opens neutral numeric data independently of configurations/runs.
// It supports standard neutral CSVs («time [s]», «Час [с]», «t [ms]» + 1..6
// «Назва [одиниця]» columns) as well as exported/legacy ballistics CSVs
// («t_ms,P_Pa,T_K,E_mm,Z,PSI,V_m_s,L_m,G_kg_s»), mapping the 6 primary curves.
func ReadSeriesCSV(data []byte) (domain.ChartData, error) {
	var chart domain.ChartData
	if len(data) > 8<<20 || !utf8.Valid(data) {
		return chart, fmt.Errorf("CSV має бути UTF-8 розміром до 8 МіБ")
	}
	reader := csv.NewReader(strings.NewReader(strings.TrimPrefix(string(data), "\ufeff")))
	header, err := reader.Read()
	if err != nil || len(header) < 2 {
		return chart, fmt.Errorf("CSV: перший стовпець «time [s]», «Час [с]», «t [ms]» або «t_ms», далі ряди даних; роздільник — кома")
	}
	if header[0] == "t_ms" {
		return readBallisticsCSV(reader, header)
	}
	if len(header) > 7 || (header[0] != "Час [с]" && header[0] != "time [s]" && header[0] != "t [ms]") {
		return chart, fmt.Errorf("CSV: перший стовпець «time [s]», «Час [с]», «t [ms]» або «t_ms», далі 1–6 рядів «Назва [одиниця]»; роздільник — кома")
	}
	timeScale := 1.0
	if header[0] == "t [ms]" {
		timeScale = 0.001
	}
	for i, label := range header[1:] {
		if label == "PSI" {
			chart.Series = append(chart.Series, domain.Series{ID: fmt.Sprintf("csv-%d", i), Name: "PSI"})
			continue
		}
		end := strings.LastIndex(label, " [")
		if end < 1 || !strings.HasSuffix(label, "]") {
			return chart, fmt.Errorf("CSV: вкажіть назву та одиницю кожного ряду")
		}
		chart.Series = append(chart.Series, domain.Series{ID: fmt.Sprintf("csv-%d", i), Name: label[:end], Unit: label[end+2 : len(label)-1]})
	}
	for rowIndex := 2; ; rowIndex++ {
		row, err := reader.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return chart, fmt.Errorf("CSV, рядок %d: %w", rowIndex, err)
		}
		if len(chart.Time) >= 20000 {
			return chart, fmt.Errorf("CSV: не більше 20000 точок")
		}
		for column, text := range row {
			n, err := strconv.ParseFloat(strings.TrimSpace(text), 64)
			if err != nil || math.IsNaN(n) || math.IsInf(n, 0) || decimalUnderflow(text, n) {
				return chart, fmt.Errorf("CSV: некоректне число, рядок %d, стовпець %d", rowIndex, column+1)
			}
			if column == 0 {
				rawTime := n
				n *= timeScale
				if math.IsNaN(n) || math.IsInf(n, 0) || (rawTime != 0 && n == 0) {
					return chart, fmt.Errorf("CSV: час поза діапазоном секунд, рядок %d", rowIndex)
				}
				chart.Time = append(chart.Time, n)
			} else {
				chart.Series[column-1].Values = append(chart.Series[column-1].Values, n)
			}
		}
	}
	return chart, chart.Validate()
}

type ballisticsColumnSpec struct {
	name  string
	unit  string
	scale float64
	aux   bool
}

var knownBallisticsCSVColumns = map[string]ballisticsColumnSpec{
	"P_Pa":   {name: "Тиск P", unit: "МПа", scale: 1e-6},
	"T_K":    {name: "Температура T", unit: "К", scale: 1},
	"V_m_s":  {name: "Швидкість V", unit: "м/с", scale: 1},
	"L_m":    {name: "Переміщення L", unit: "м", scale: 1},
	"PSI":    {name: "Частка згорілого Ψ", unit: "частка", scale: 1},
	"G_kg_s": {name: "Газоприплив G", unit: "кг/с", scale: 1},
	"E_mm":   {name: "Товщина згорілого шару E", unit: "мм", scale: 1, aux: true},
	"Z":      {name: "Відносна товщина Z", unit: "частка", scale: 1, aux: true},
}

func readBallisticsCSV(reader *csv.Reader, header []string) (domain.ChartData, error) {
	var chart domain.ChartData
	if len(header) > 9 {
		return chart, fmt.Errorf("CSV: занадто багато стовпців у балістичному файлі")
	}
	type colMap struct {
		seriesIdx int // -1 when validated but skipped (aux column when >6 series)
		scale     float64
	}
	// Decide whether to skip auxiliary E_mm/Z columns when more than 6 data columns exist.
	dropAux := len(header)-1 > 6
	mapping := make([]colMap, len(header)-1)
	for i, label := range header[1:] {
		spec, ok := knownBallisticsCSVColumns[strings.TrimSpace(label)]
		if !ok {
			end := strings.LastIndex(label, " [")
			if end < 1 || !strings.HasSuffix(label, "]") {
				return chart, fmt.Errorf("CSV: невідомий стовпець балістичного файлу: %s", label)
			}
			spec = ballisticsColumnSpec{name: label[:end], unit: label[end+2 : len(label)-1], scale: 1}
		}
		if dropAux && spec.aux {
			mapping[i] = colMap{seriesIdx: -1, scale: spec.scale}
			continue
		}
		if len(chart.Series) >= 6 {
			return chart, fmt.Errorf("CSV: підтримується не більше 6 рядів на графіку")
		}
		mapping[i] = colMap{seriesIdx: len(chart.Series), scale: spec.scale}
		chart.Series = append(chart.Series, domain.Series{
			ID:   fmt.Sprintf("csv-%d", len(chart.Series)),
			Name: spec.name,
			Unit: spec.unit,
		})
	}
	if len(chart.Series) == 0 {
		return chart, fmt.Errorf("CSV: відсутні ряди даних")
	}

	rowVals := make([]float64, len(chart.Series))
	for rowIndex := 2; ; rowIndex++ {
		row, err := reader.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return chart, fmt.Errorf("CSV, рядок %d: %w", rowIndex, err)
		}
		var tSec float64
		for column, text := range row {
			trimmed := strings.TrimSpace(text)
			n, err := strconv.ParseFloat(trimmed, 64)
			if err != nil || math.IsNaN(n) || math.IsInf(n, 0) || decimalUnderflow(trimmed, n) {
				return chart, fmt.Errorf("CSV: некоректне число, рядок %d, стовпець %d", rowIndex, column+1)
			}
			if column == 0 {
				rawTime := n
				tSec = n * 0.001
				if math.IsNaN(tSec) || math.IsInf(tSec, 0) || (rawTime != 0 && tSec == 0) {
					return chart, fmt.Errorf("CSV: час поза діапазоном секунд, рядок %d", rowIndex)
				}
			} else {
				m := mapping[column-1]
				if m.seriesIdx >= 0 {
					scaled := n * m.scale
					if math.IsNaN(scaled) || math.IsInf(scaled, 0) {
						return chart, fmt.Errorf("CSV: некоректне число, рядок %d, стовпець %d", rowIndex, column+1)
					}
					rowVals[m.seriesIdx] = scaled
				}
			}
		}
		// Legacy BAS CSV exports (e.g. 2A65.CSV) can emit duplicate rounded t_ms rows;
		// keep the latest values for identical timestamps, while rejecting backwards time.
		if nPts := len(chart.Time); nPts > 0 && tSec == chart.Time[nPts-1] {
			for sIdx, val := range rowVals {
				chart.Series[sIdx].Values[nPts-1] = val
			}
			continue
		}
		if len(chart.Time) >= 20000 {
			return chart, fmt.Errorf("CSV: не більше 20000 точок")
		}
		chart.Time = append(chart.Time, tSec)
		for sIdx, val := range rowVals {
			chart.Series[sIdx].Values = append(chart.Series[sIdx].Values, val)
		}
	}
	return chart, chart.Validate()
}

func decimalUnderflow(text string, value float64) bool {
	if value != 0 {
		return false
	}
	mantissa := strings.FieldsFunc(text, func(r rune) bool { return r == 'e' || r == 'E' })
	return len(mantissa) > 0 && strings.ContainsAny(mantissa[0], "123456789")
}
