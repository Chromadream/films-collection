package main

import (
	"encoding/csv"
	"flag"
	"fmt"
	"html/template"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Movie represents one row from the Inventory sheet.
type Movie struct {
	Name    string
	Format  string
	Label   string
	Region  string
	Notes   string
	Notes2  string
	Watched string
}

// Stats holds computed summary statistics.
type Stats struct {
	Total         int
	Watched       int
	Unwatched     int
	InProgress    int
	WatchedPct    float64
	UnwatchedPct  float64
	InProgressPct float64
	TopBrand      string
	TopCount      int
	LabelCounts   []LabelCount // sorted descending
	FormatCounts  []LabelCount
	RegionCounts  []LabelCount
}

type LabelCount struct {
	Name  string
	Count int
	Pct   float64
}

// pageData is the full data passed to the HTML template.
type pageData struct {
	Movies       []Movie
	Stats        Stats
	Generated    string
	Subheading   string
	WatchedDeg   float64
	InProgDeg    float64
	UnwatchedDeg float64
}

func main() {
	urlFlag := flag.String("url", "", "Google Sheets published CSV URL")
	outputFlag := flag.String("output", "index.html", "Output HTML file path")
	subheadingFlag := flag.String("subheading", "", "Subheading text below the title")
	flag.Parse()

	url := *urlFlag
	if url == "" {
		url = os.Getenv("SHEETS_CSV_URL")
	}
	if url == "" {
		log.Fatal("No URL provided. Use --url flag or SHEETS_CSV_URL env var.")
	}

	subheading := *subheadingFlag
	if subheading == "" {
		subheading = os.Getenv("SHEETS_SUBHEADING")
	}

	log.Printf("Fetching sheet from %s", url)
	movies, err := fetchAndParseCSV(url)
	if err != nil {
		log.Fatalf("Failed to fetch/parse CSV: %v", err)
	}
	log.Printf("Parsed %d movies", len(movies))

	resolveOthersLabels(movies)
	log.Printf("Resolved 'others' labels")

	stats := calculateStats(movies)
	log.Printf("Stats: %d total, %d watched, %d unwatched, %d in-progress", stats.Total, stats.Watched, stats.Unwatched, stats.InProgress)

	err = generateHTML(movies, stats, *outputFlag, subheading)
	if err != nil {
		log.Fatalf("Failed to generate HTML: %v", err)
	}

	log.Printf("Generated %s (%d movies)", *outputFlag, len(movies))
}

// ---------------------------------------------------------------------------
// CSV fetch & parse
// ---------------------------------------------------------------------------

func fetchAndParseCSV(url string) ([]Movie, error) {
	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Get(url)
	if err != nil {
		return nil, fmt.Errorf("HTTP GET failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}

	// Read all for debugging if needed; use csv.Reader
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("reading body: %w", err)
	}

	r := csv.NewReader(strings.NewReader(string(body)))
	r.LazyQuotes = true
	r.TrimLeadingSpace = true

	records, err := r.ReadAll()
	if err != nil {
		return nil, fmt.Errorf("CSV parse: %w", err)
	}

	if len(records) < 2 {
		return nil, fmt.Errorf("CSV has no data rows")
	}

	// Find header indices (case-insensitive match, trimmed)
	header := records[0]
	nameIdx := findHeader(header, "name")
	formatIdx := findHeader(header, "format")
	labelIdx := findHeader(header, "label")
	regionIdx := findHeader(header, "region")
	notesIdx := findHeader(header, "notes")
	notes2Idx := findHeader(header, "notes 2")
	watchedIdx := findHeader(header, "watched")

	if nameIdx < 0 {
		return nil, fmt.Errorf("required column 'Name' not found in CSV headers: %v", header)
	}

	var movies []Movie
	for _, row := range records[1:] {
		name := safeGet(row, nameIdx)
		// Skip rows without a name (blank rows, summary rows that leaked in)
		if strings.TrimSpace(name) == "" {
			continue
		}
		// Skip summary/statistic rows that leaked outside the data grid
		if isSummaryRow(name) {
			continue
		}

		movies = append(movies, Movie{
			Name:    name,
			Format:  safeGet(row, formatIdx),
			Label:   safeGet(row, labelIdx),
			Region:  safeGet(row, regionIdx),
			Notes:   safeGet(row, notesIdx),
			Notes2:  safeGet(row, notes2Idx),
			Watched: safeGet(row, watchedIdx),
		})
	}

	return movies, nil
}

func findHeader(headers []string, target string) int {
	t := strings.ToLower(strings.TrimSpace(target))
	for i, h := range headers {
		if strings.ToLower(strings.TrimSpace(h)) == t {
			return i
		}
	}
	return -1
}

func safeGet(row []string, idx int) string {
	if idx < 0 || idx >= len(row) {
		return ""
	}
	return strings.TrimSpace(row[idx])
}

// isSummaryRow filters out summary/stats rows that may appear in the CSV
// outside the main data grid.
func isSummaryRow(name string) bool {
	name = strings.ToLower(strings.TrimSpace(name))
	summaryKeywords := []string{
		"statistics", "brand most owned", "watched", "unwatched",
		"total owned", "watch %",
	}
	for _, kw := range summaryKeywords {
		if strings.Contains(name, kw) {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------------------
// "Others" label resolution
// ---------------------------------------------------------------------------

var othersRE = regexp.MustCompile(`(?i)^others\b`)
var vsOCNRE = regexp.MustCompile(`(?i)^vinegar syndrome \(and ocn\)$`)
var labelExtractRE = regexp.MustCompile(`(?i)(?:actual label|label)\s*:\s*(.+)$`)
var partnerLabelRE = regexp.MustCompile(`(?i)partner\s*label\s*:\s*(.+)$`)

func resolveOthersLabels(movies []Movie) {
	for i := range movies {
		// Handle "others (check notes for actual label)"
		if othersRE.MatchString(movies[i].Label) {
			for _, field := range []string{movies[i].Notes, movies[i].Notes2} {
				matches := labelExtractRE.FindStringSubmatch(field)
				if len(matches) >= 2 {
					resolved := strings.TrimSpace(matches[1])
					// Remove trailing punctuation
					resolved = strings.TrimRight(resolved, ".,;:!?")
					log.Printf("  Resolved 'others' → %q (from %q)", resolved, field)
					movies[i].Label = resolved
					break
				}
			}
		}

		// Handle "Vinegar Syndrome (and OCN)" → extract partner label from notes,
		// otherwise just use "Vinegar Syndrome" (OCN is their publishing arm)
		if vsOCNRE.MatchString(movies[i].Label) {
			resolved := "Vinegar Syndrome"
			for _, field := range []string{movies[i].Notes, movies[i].Notes2} {
				matches := partnerLabelRE.FindStringSubmatch(field)
				if len(matches) >= 2 {
					resolved = strings.TrimSpace(matches[1])
					// Remove trailing punctuation
					resolved = strings.TrimRight(resolved, ".,;:!?")
					break
				}
			}
			log.Printf("  Resolved 'Vinegar Syndrome (and OCN)' → %q", resolved)
			movies[i].Label = resolved
		}
	}
}

// ---------------------------------------------------------------------------
// Statistics
// ---------------------------------------------------------------------------

func calculateStats(movies []Movie) Stats {
	s := Stats{
		Total: len(movies),
	}
	labelMap := make(map[string]int)
	formatMap := make(map[string]int)
	regionMap := make(map[string]int)

	for _, m := range movies {
		labelMap[m.Label]++
		formatMap[m.Format]++
		regionMap[m.Region]++

		switch strings.ToLower(strings.TrimSpace(m.Watched)) {
		case "y":
			s.Watched++
		case "n":
			s.Unwatched++
		default:
			s.InProgress++
		}
	}

	s.LabelCounts = sortedCounts(labelMap, s.Total)
	s.FormatCounts = sortedCounts(formatMap, s.Total)
	s.RegionCounts = sortedCounts(regionMap, s.Total)

	if s.Total > 0 {
		s.WatchedPct = float64(s.Watched) / float64(s.Total) * 100
		s.UnwatchedPct = float64(s.Unwatched) / float64(s.Total) * 100
		s.InProgressPct = float64(s.InProgress) / float64(s.Total) * 100
	}

	if len(s.LabelCounts) > 0 {
		s.TopBrand = s.LabelCounts[0].Name
		s.TopCount = s.LabelCounts[0].Count
	}

	return s
}

func sortedCounts(m map[string]int, total int) []LabelCount {
	var result []LabelCount
	for name, count := range m {
		pct := 0.0
		if total > 0 {
			pct = float64(count) / float64(total) * 100
		}
		result = append(result, LabelCount{Name: name, Count: count, Pct: pct})
	}
	sort.Slice(result, func(i, j int) bool {
		return result[i].Count > result[j].Count
	})
	return result
}

// ---------------------------------------------------------------------------
// HTML generation
// ---------------------------------------------------------------------------

var htmlTemplate = template.Must(template.New("page").Funcs(template.FuncMap{
	"lower":            strings.ToLower,
}).Parse(`<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Jon's films collection</title>
<link rel="stylesheet" href="https://cdnjs.cloudflare.com/ajax/libs/concrete.css/3.0.0/concrete.min.css">
<style>
  :root {
    --donut-unwatched: #ddd;
    --donut-progress: #999;
    --sticky-bg: #fff;
  }
  @media (prefers-color-scheme: dark) {
    :root {
      --donut-unwatched: #333;
      --donut-progress: #666;
      --sticky-bg: #111;
    }
  }
  body { max-width: 1100px; margin: 0 auto; padding: 1rem 1.5rem 3rem; }
  header {
    text-align: center; padding: 2rem 0 1rem;
    border-bottom: 1px solid; margin-bottom: 2rem;
  }
  header p { font-size: 0.9rem; }

  [data-stats] {
    display: grid;
    grid-template-columns: repeat(3, 1fr);
    gap: 1rem; margin-bottom: 2rem;
  }
  [data-stat] {
    border: 1px solid; padding: 1.25rem; text-align: center;
  }
  [data-stat] strong {
    font-size: 2rem; font-weight: 700; display: block;
  }
  [data-stat] small {
    font-size: 0.75rem; text-transform: uppercase; letter-spacing: 0.05em;
    display: block; margin-top: 0.25rem; opacity: 0.65;
  }

  [data-donut-section] {
    display: flex; flex-wrap: wrap; gap: 2rem;
    align-items: center; justify-content: center;
    margin-bottom: 2rem; padding: 1.5rem;
    border: 1px solid;
  }
  [data-donut] {
    width: 180px; height: 180px; border-radius: 50%; position: relative;
  }
  [data-donut]::after {
    content: attr(data-pct);
    position: absolute; top: 50%; left: 50%;
    transform: translate(-50%, -50%);
    width: 55%; height: 55%; border-radius: 50%;
    background: var(--sticky-bg);
    display: flex; align-items: center; justify-content: center;
    font-size: 1.4rem; font-weight: 700;
  }
  [data-donut-section] ul {
    list-style: none; padding: 0; border: none;
  }
  [data-donut-section] li {
    display: flex; align-items: center; gap: 0.5rem;
    margin-bottom: 0.5rem; font-size: 0.9rem;
    border: none;
  }

  [data-bar-row] {
    display: flex; align-items: center; margin-bottom: 0.4rem; font-size: 0.85rem;
  }
  [data-bar-row] > span:first-child {
    width: 160px; flex-shrink: 0; text-align: right;
    padding-right: 0.75rem; white-space: nowrap;
    overflow: hidden; text-overflow: ellipsis;
  }
  [data-bar-row] > div {
    flex: 1; height: 16px; border: 1px solid; overflow: hidden;
  }
  [data-bar-row] > div > div {
    height: 100%; background: currentColor; opacity: 0.35; min-width: 2px;
  }
  [data-bar-row] > small {
    width: 50px; flex-shrink: 0; padding-left: 0.5rem; font-variant-numeric: tabular-nums;
  }

  [data-table-controls] {
    display: flex; gap: 0.75rem; margin-bottom: 1rem; flex-wrap: wrap;
  }
  table { width: 100%; font-size: 0.85rem; }
  thead th {
    cursor: pointer; user-select: none;
    position: sticky; top: 0; z-index: 1;
    background: var(--sticky-bg);
  }
  thead th:hover { text-decoration: underline; }
  thead th[aria-sort] [data-sort-arrow] { opacity: 1; font-size: 0.6rem; }
  [data-sort-arrow] { opacity: 0.4; font-size: 0.6rem; margin-left: 0.25rem; }


  [data-fmt-badge] {
    display: inline-block; padding: 0.1rem 0.4rem;
    font-size: 0.7rem; font-weight: 600; text-transform: uppercase;
    letter-spacing: 0.03em;
  }

  [data-watched="y"] td:last-child { font-weight: 700; }
  [data-watched="n"] td:last-child { opacity: 0.4; }
  [data-watched]:not([data-watched="y"]):not([data-watched="n"]) td:last-child { font-style: italic; }

  footer {
    text-align: center; font-size: 0.8rem;
    margin-top: 3rem; padding-top: 1.5rem;
    border-top: 1px solid;
  }

  @media (max-width: 600px) {
    [data-donut-section] { flex-direction: column; }
    [data-bar-row] > span:first-child { width: 100px; }
    [data-stats] { grid-template-columns: repeat(2, 1fr); }
  }
</style>
</head>
<body>

<header>
  <h1>Jon's films collection</h1>
  {{if .Subheading}}<blockquote>{{.Subheading}}</blockquote>{{end}}
</header>

<main>

<section>
  <h2>Overview</h2>
  <div data-stats>
    <div data-stat><strong>{{.Stats.Total}}</strong><small>Total Owned</small></div>
    <div data-stat title="In-progress titles are counted as unwatched"><strong>{{printf "%.1f%%" .Stats.WatchedPct}}</strong><small>Watch Rate</small></div>
    <div data-stat><strong>{{.Stats.TopBrand}}</strong><small>Top Label ({{.Stats.TopCount}})</small></div>
    <div data-stat><strong>{{.Stats.Watched}}</strong><small>Watched</small></div>
    {{if .Stats.InProgress}}
    <div data-stat><strong>{{.Stats.InProgress}}</strong><small>In Progress</small></div>
    {{else}}
    <div data-stat><strong>0</strong><small>In Progress</small></div>
    {{end}}
    <div data-stat><strong>{{.Stats.Unwatched}}</strong><small>Unwatched</small></div>
  </div>
</section>

<section>
  <h2>Watch Progress</h2>
  <figure data-donut-section>
    <div data-donut data-pct="{{printf "%.0f" .Stats.WatchedPct}}%" style="background: conic-gradient(
      currentColor 0deg {{printf "%.2f" .WatchedDeg}}deg,
      var(--donut-progress) {{printf "%.2f" .WatchedDeg}}deg {{printf "%.2f" .InProgDeg}}deg,
      var(--donut-unwatched) {{printf "%.2f" .InProgDeg}}deg 360deg
    );" role="img" aria-label="{{printf "%.0f" .Stats.WatchedPct}} percent watched"></div>
    <figcaption>
      <ul>
        <li><span style="display:inline-block;width:14px;height:14px;vertical-align:middle;margin-right:0.5rem;background:currentColor"></span> Watched: {{.Stats.Watched}} ({{printf "%.1f" .Stats.WatchedPct}}%)</li>
        <li><span style="display:inline-block;width:14px;height:14px;vertical-align:middle;margin-right:0.5rem;background:var(--donut-unwatched)"></span> Unwatched: {{.Stats.Unwatched}} ({{printf "%.1f" .Stats.UnwatchedPct}}%)</li>
        {{if .Stats.InProgress}}<li><span style="display:inline-block;width:14px;height:14px;vertical-align:middle;margin-right:0.5rem;background:var(--donut-progress)"></span> In Progress: {{.Stats.InProgress}} ({{printf "%.1f" .Stats.InProgressPct}}%)</li>{{end}}
      </ul>
    </figcaption>
  </figure>
</section>

{{if .Stats.LabelCounts}}
<section>
  <h2>Labels</h2>
  <figure>
    {{range .Stats.LabelCounts}}
    <div data-bar-row>
      <span title="{{.Name}}">{{.Name}}</span>
      <div><div style="width:{{printf "%.1f" .Pct}}%"></div></div>
      <small>{{.Count}}</small>
    </div>
    {{end}}
  </figure>
</section>
{{end}}

{{if .Stats.FormatCounts}}
<section>
  <h2>Formats</h2>
  <figure>
    {{range .Stats.FormatCounts}}
    <div data-bar-row>
      <span>{{.Name}}</span>
      <div><div style="width:{{printf "%.1f" .Pct}}%"></div></div>
      <small>{{.Count}}</small>
    </div>
    {{end}}
  </figure>
</section>
{{end}}

<section>
  <h2>Inventory ({{len .Movies}} titles)</h2>
  <div data-table-controls>
    <input type="search" id="search" placeholder="Search..." oninput="filterTable()">
  </div>
  <table id="inventory">
    <thead>
      <tr>
        <th onclick="sortTable(0)" aria-sort="ascending">Name <span data-sort-arrow>^</span></th>
        <th onclick="sortTable(1)">Format <span data-sort-arrow>v</span></th>
        <th onclick="sortTable(2)">Label <span data-sort-arrow>v</span></th>
        <th onclick="sortTable(3)">Watched <span data-sort-arrow>v</span></th>
      </tr>
    </thead>
    <tbody>
      {{range $i, $m := .Movies}}
      <tr data-label="{{$m.Label}}" data-watched="{{$m.Watched | lower}}" data-format="{{$m.Format}}">
        <td><strong>{{$m.Name}}</strong></td>
        <td><span data-fmt-badge>{{$m.Format}}</span></td>
        <td>{{$m.Label}}</td>
        <td>{{if eq (lower $m.Watched) "y"}}&#x2713;{{else if eq (lower $m.Watched) "n"}}&mdash;{{else}}{{lower $m.Watched}}{{end}}</td>
      </tr>
      {{end}}
    </tbody>
  </table>
</section>

</main>

<footer>
  <p>Generated from Google Sheets &middot; {{.Generated}} &middot; <a href="https://github.com/Chromadream/films-collection">films-collection</a></p>
</footer>

<script>
let sortCol = -1;
let sortAsc = true;

function sortTable(col) {
  const table = document.getElementById('inventory');
  const tbody = table.querySelector('tbody');
  const rows = Array.from(tbody.querySelectorAll('tr'));

  sortAsc = (sortCol === col) ? !sortAsc : true;
  sortCol = col;

  table.querySelectorAll('thead th').forEach((th, i) => {
    if (i === col) {
      th.setAttribute('aria-sort', sortAsc ? 'ascending' : 'descending');
    } else {
      th.removeAttribute('aria-sort');
    }
    const arrow = th.querySelector('[data-sort-arrow]');
    if (arrow) arrow.textContent = (i === col && sortAsc) ? '^' : 'v';
  });

  rows.sort((a, b) => {
    let va = a.cells[col].textContent.trim();
    let vb = b.cells[col].textContent.trim();
    return sortAsc ? va.localeCompare(vb, undefined, {sensitivity: 'base'}) : vb.localeCompare(va, undefined, {sensitivity: 'base'});
  });

  rows.forEach(r => tbody.appendChild(r));
}

function filterTable() {
  const search = document.getElementById('search').value.toLowerCase();

  document.querySelectorAll('#inventory tbody tr').forEach(row => {
    const text = row.textContent.toLowerCase();
    row.style.display = (!search || text.includes(search)) ? '' : 'none';
  });
}
</script>

</body>
</html>`))

func generateHTML(movies []Movie, stats Stats, outputPath string, subheading string) error {
	watchedDeg := stats.WatchedPct * 3.6
	inProgDeg := (stats.WatchedPct + stats.InProgressPct) * 3.6
	data := pageData{
		Movies:       movies,
		Stats:        stats,
		Generated:    time.Now().Format("2006-01-02 15:04:05 MST"),
		Subheading:   subheading,
		WatchedDeg:   watchedDeg,
		InProgDeg:    inProgDeg,
		UnwatchedDeg: 360.0,
	}

	if dir := filepath.Dir(outputPath); dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("create output directory: %w", err)
		}
	}

	f, err := os.Create(outputPath)
	if err != nil {
		return fmt.Errorf("create output file: %w", err)
	}
	defer f.Close()

	return htmlTemplate.Execute(f, data)
}
