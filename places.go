package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode"
)

// ---- where a day of the journal was, and the weather there ----
//
// Part of the journal, not a source: a source feeds the work report, and
// where somebody was has no business there. A piece of material can carry the
// place it was written at, and a day can be given one by itself. Nothing is
// located without being asked: a place is there because somebody put it.
//
// The weather follows from the place. It is asked of Open-Meteo, which needs
// no key and is told a position about 10 km coarse and the day, nothing else.

const (
	maxPlaceName   = 60
	maxKnownPlaces = 40
	maxDayPlaces   = 12
	maxDayWeather  = 4 // places a day's weather is asked for
	weatherAge     = 3 * time.Hour
	// The forecast address also answers for the last three months; what is
	// older is in the archive, which in turn lags some days behind.
	forecastDays = 85
)

// Vars, so that a test can stand in for the service.
var (
	weatherURL        = "https://api.open-meteo.com/v1/forecast"
	weatherArchiveURL = "https://archive-api.open-meteo.com/v1/archive"
	placeSearchURL    = "https://geocoding-api.open-meteo.com/v1/search"
	weatherClient     = &http.Client{Timeout: 6 * time.Second}
)

// Place is somewhere with a name. The position is optional, and kept to
// about a kilometre: enough to know a place again, not to find a door.
type Place struct {
	Name string   `json:"name"`
	Lat  *float64 `json:"lat,omitempty"`
	Lon  *float64 `json:"lon,omitempty"`
}

// KnownPlace is a place that was used before, offered again.
type KnownPlace struct {
	Place
	Used time.Time `json:"used_at"`
}

// DayWeather is a day's weather at one place.
type DayWeather struct {
	Place string    `json:"place"`
	Lat   float64   `json:"lat"`
	Lon   float64   `json:"lon"`
	Code  int       `json:"code"` // WMO 4677, as Open-Meteo gives it
	Text  string    `json:"text"`
	Min   float64   `json:"min_c"`
	Max   float64   `json:"max_c"`
	Rain  float64   `json:"precipitation_mm"`
	Final bool      `json:"final"` // read after the day was over
	At    time.Time `json:"read_at"`
}

// journalAround is what is kept beside a day's material.
type journalAround struct {
	Places  []Place      `json:"places,omitempty"` // given to the day itself
	Weather []DayWeather `json:"weather,omitempty"`
}

func aroundPath(date string) string { return filepath.Join(journalDir(date), "around.json") }
func knownPlacesPath() string       { return filepath.Join(journalRoot(), "places.json") }

func readAround(date string) journalAround {
	var a journalAround
	readJSONFile(aroundPath(date), &a)
	return a
}

func saveAround(date string, a journalAround) error {
	if err := os.MkdirAll(journalDir(date), 0o755); err != nil {
		return err
	}
	return writeJSON(aroundPath(date), a)
}

func roundTo(v float64, digits int) float64 {
	p := math.Pow(10, float64(digits))
	return math.Round(v*p) / p
}

func cleanPlace(p *Place) (*Place, error) {
	if p == nil {
		return nil, nil
	}
	out := Place{Name: strings.Join(strings.Fields(p.Name), " ")}
	if out.Name == "" {
		return nil, usageErr("", "a place needs a name.")
	}
	if len([]rune(out.Name)) > maxPlaceName {
		return nil, usageErr("", "a place's name holds at most %d characters.", maxPlaceName)
	}
	if (p.Lat == nil) != (p.Lon == nil) {
		return nil, usageErr("give both, or only the name", "a position is a latitude and a longitude.")
	}
	if p.Lat != nil {
		lat, lon := *p.Lat, *p.Lon
		if !(lat >= -90 && lat <= 90 && lon >= -180 && lon <= 180) {
			return nil, usageErr("", "latitude goes from -90 to 90 and longitude from -180 to 180.")
		}
		lat, lon = roundTo(lat, 2), roundTo(lon, 2)
		out.Lat, out.Lon = &lat, &lon
	}
	return &out, nil
}

func knownPlaces() []KnownPlace {
	out := []KnownPlace{}
	readJSONFile(knownPlacesPath(), &out)
	return out
}

// usePlace settles a place that is about to be filed: a name that is known
// brings its position along, and a new one is known from now on. An agent
// does not move a place the user has. The caller holds the lock.
func usePlace(p Place, by string) Place {
	list := knownPlaces()
	at := -1
	for i, k := range list {
		if strings.EqualFold(k.Name, p.Name) {
			at = i
			break
		}
	}
	if at < 0 {
		list = append(list, KnownPlace{Place: p, Used: time.Now()})
	} else {
		k := &list[at]
		switch {
		case p.Lat == nil:
			p = k.Place
		case k.Lat == nil || trusted(by):
			k.Place = p
		}
		k.Used = time.Now()
	}
	sort.SliceStable(list, func(i, j int) bool { return list[i].Used.After(list[j].Used) })
	_ = os.MkdirAll(journalRoot(), 0o755)
	_ = writeJSON(knownPlacesPath(), list[:min(len(list), maxKnownPlaces)])
	return p
}

// forgetPlace stops offering a place. Days that carry it keep it.
func forgetPlace(name string) error {
	release, err := lockFile("hub.lock")
	if err != nil {
		return err
	}
	defer release()
	keep := []KnownPlace{}
	for _, k := range knownPlaces() {
		if !strings.EqualFold(k.Name, strings.TrimSpace(name)) {
			keep = append(keep, k)
		}
	}
	return writeJSON(knownPlacesPath(), keep)
}

// placesOf are a day's places: its own first, then those of its material.
func placesOf(a journalAround, material []Material) []Place {
	var out []Place
	seen := map[string]bool{}
	add := func(p Place) {
		if key := strings.ToLower(p.Name); !seen[key] {
			seen[key] = true
			out = append(out, p)
		}
	}
	for _, p := range a.Places {
		add(p)
	}
	for _, m := range material {
		if m.Place != nil {
			add(*m.Place)
		}
	}
	return out
}

// weatherSpots are the coarse positions a day's weather is asked for, each
// named after the first place in it.
func weatherSpots(places []Place) []DayWeather {
	var out []DayWeather
	seen := map[[2]float64]bool{}
	for _, p := range places {
		if p.Lat == nil || len(out) >= maxDayWeather {
			continue
		}
		at := [2]float64{roundTo(*p.Lat, 1), roundTo(*p.Lon, 1)}
		if !seen[at] {
			seen[at] = true
			out = append(out, DayWeather{Place: p.Name, Lat: at[0], Lon: at[1]})
		}
	}
	return out
}

// placeArg reads --place and --at.
func placeArg(name, at string) (*Place, error) {
	if name == "" && at == "" {
		return nil, nil
	}
	p := Place{Name: name}
	if at != "" {
		var lat, lon float64
		if n, _ := fmt.Sscanf(strings.ReplaceAll(at, " ", ""), "%g,%g", &lat, &lon); n != 2 {
			return nil, usageErr("--at 31.22,121.46", "--at is a latitude and a longitude with a comma between them.")
		}
		p.Lat, p.Lon = &lat, &lon
	}
	return cleanPlace(&p)
}

// dayAround puts a day's places and weather into what is shown of it. due
// says that some of the weather was not read yet, or before the day was over.
func dayAround(date string, material []Material) (places []Place, weather []DayWeather, due bool) {
	a := readAround(date)
	places = placesOf(a, material)
	for _, spot := range weatherSpots(places) {
		found := false
		for _, w := range a.Weather {
			if w.Lat == spot.Lat && w.Lon == spot.Lon {
				found, w.Place = true, spot.Place
				weather = append(weather, w)
				due = due || (!w.Final && time.Since(w.At) > weatherAge)
			}
		}
		due = due || !found
	}
	return places, weather, due && !loadJournalStyle().SkipWeather
}

// addDayPlace gives a day a place of its own, without any material.
func addDayPlace(date string, p *Place, by string) error {
	p, err := cleanPlace(p)
	if err != nil {
		return err
	}
	if p == nil {
		return usageErr("", "which place?")
	}
	release, err := lockFile("hub.lock")
	if err != nil {
		return err
	}
	defer release()
	a := readAround(date)
	kept := a.Places[:0:0]
	for _, x := range a.Places {
		if !strings.EqualFold(x.Name, p.Name) {
			kept = append(kept, x)
		}
	}
	if len(kept) >= maxDayPlaces {
		return usageErr("", "a day takes at most %d places.", maxDayPlaces)
	}
	a.Places = append(kept, usePlace(*p, by))
	if isAgent(by) {
		audit(by, "journal.place", date, "gave the day a place")
	}
	return saveAround(date, a)
}

// removeDayPlace takes a place off a day and off the material that carries it.
func removeDayPlace(date, name string) error {
	release, err := lockFile("hub.lock")
	if err != nil {
		return err
	}
	defer release()
	name = strings.TrimSpace(name)
	a, found := readAround(date), false
	kept := a.Places[:0:0]
	for _, x := range a.Places {
		if strings.EqualFold(x.Name, name) {
			found = true
			continue
		}
		kept = append(kept, x)
	}
	a.Places = kept
	material, changed := readMaterial(date), false
	for i, m := range material {
		if m.Place != nil && strings.EqualFold(m.Place.Name, name) {
			material[i].Place, changed = nil, true
		}
	}
	if !found && !changed {
		return &CLIError{Msg: fmt.Sprintf("%s does not have the place %q.", date, name), Code: exitFailure, HTTP: http.StatusNotFound}
	}
	if changed {
		if err := saveMaterial(date, material); err != nil {
			return err
		}
	}
	// The weather of a place that is gone goes with it.
	spots := weatherSpots(placesOf(a, material))
	var weather []DayWeather
	for _, w := range a.Weather {
		for _, s := range spots {
			if w.Lat == s.Lat && w.Lon == s.Lon {
				weather = append(weather, w)
			}
		}
	}
	a.Weather = weather
	return saveAround(date, a)
}

// refreshWeather reads what is missing of a day's weather, or was read
// before the day was over. It is never in the way of anything: callers go on
// without the weather when it fails.
func refreshWeather(date string) error {
	material := readMaterial(date)
	if _, _, due := dayAround(date, material); !due {
		return nil
	}
	have := map[[2]float64]DayWeather{}
	for _, w := range readAround(date).Weather {
		have[[2]float64{w.Lat, w.Lon}] = w
	}
	var got []DayWeather
	var failed error
	for _, spot := range weatherSpots(placesOf(readAround(date), material)) {
		if w, ok := have[[2]float64{spot.Lat, spot.Lon}]; ok && (w.Final || time.Since(w.At) <= weatherAge) {
			continue
		}
		w, err := fetchWeather(spot, date)
		if err != nil {
			failed = err
			continue
		}
		got = append(got, w)
	}
	if len(got) == 0 {
		return failed
	}
	release, err := lockFile("hub.lock")
	if err != nil {
		return err
	}
	defer release()
	a := readAround(date) // again: the reading took its time
	for _, w := range got {
		kept := a.Weather[:0:0]
		for _, x := range a.Weather {
			if x.Lat != w.Lat || x.Lon != w.Lon {
				kept = append(kept, x)
			}
		}
		a.Weather = append(kept, w)
	}
	if err := saveAround(date, a); err != nil {
		return err
	}
	return failed
}

func weatherGet(address string, q url.Values, into any) error {
	resp, err := weatherClient.Get(address + "?" + q.Encode())
	if err != nil {
		// The address carries the position; an error is shown and logged.
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return fail("try again later", "Open-Meteo could not be reached: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fail("try again later", "Open-Meteo answered %s.", resp.Status)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(into); err != nil {
		return fail("try again later", "Open-Meteo's answer could not be read.")
	}
	return nil
}

func fetchWeather(spot DayWeather, date string) (DayWeather, error) {
	day, err := time.ParseInLocation(dateFmt, date, time.Local)
	if err != nil {
		return spot, err
	}
	address := weatherURL
	if time.Since(day) > forecastDays*24*time.Hour {
		address = weatherArchiveURL
	}
	var out struct {
		Offset int `json:"utc_offset_seconds"`
		Daily  struct {
			Time []string   `json:"time"`
			Code []*float64 `json:"weather_code"`
			Max  []*float64 `json:"temperature_2m_max"`
			Min  []*float64 `json:"temperature_2m_min"`
			Rain []*float64 `json:"precipitation_sum"`
		} `json:"daily"`
	}
	err = weatherGet(address, url.Values{
		"latitude": {fmt.Sprintf("%.1f", spot.Lat)}, "longitude": {fmt.Sprintf("%.1f", spot.Lon)},
		"daily":    {"weather_code,temperature_2m_max,temperature_2m_min,precipitation_sum"},
		"timezone": {"auto"}, "start_date": {date}, "end_date": {date},
	}, &out)
	if err != nil {
		return spot, err
	}
	d := out.Daily
	first := func(v []*float64) *float64 {
		if len(v) == 0 {
			return nil
		}
		return v[0]
	}
	code, hi, lo := first(d.Code), first(d.Max), first(d.Min)
	if len(d.Time) == 0 || d.Time[0] != date || code == nil || hi == nil || lo == nil {
		return spot, fail("", "Open-Meteo has no weather for %s.", date)
	}
	spot.Code, spot.Max, spot.Min = int(*code), *hi, *lo
	if rain := first(d.Rain); rain != nil {
		spot.Rain = *rain
	}
	spot.Text = weatherText(spot.Code)
	spot.At = time.Now()
	// The day is over when it is over there.
	over, _ := time.ParseInLocation(dateFmt, date, time.FixedZone("", out.Offset))
	spot.Final = spot.At.After(over.AddDate(0, 0, 1))
	return spot, nil
}

// weatherText is a WMO weather code in words.
func weatherText(code int) string {
	if t, ok := map[int]string{0: "clear", 1: "mostly clear", 2: "partly cloudy", 3: "overcast", 45: "fog", 48: "freezing fog",
		51: "light drizzle", 53: "drizzle", 55: "heavy drizzle", 56: "freezing drizzle", 57: "freezing drizzle",
		61: "light rain", 63: "rain", 65: "heavy rain", 66: "freezing rain", 67: "freezing rain",
		71: "light snow", 73: "snow", 75: "heavy snow", 77: "snow grains", 80: "light showers", 81: "showers", 82: "heavy showers",
		85: "snow showers", 86: "heavy snow showers", 95: "thunderstorm", 96: "thunderstorm with hail", 99: "thunderstorm with hail"}[code]; ok {
		return t
	}
	return fmt.Sprintf("weather code %d", code)
}

func (w DayWeather) line() string {
	s := fmt.Sprintf("%s: %s, %.0f to %.0f°C", w.Place, w.Text, w.Min, w.Max)
	if w.Rain >= 0.1 {
		s += fmt.Sprintf(", %.1f mm of precipitation", w.Rain)
	}
	return s
}

// aroundLines say where a day was, each place with its weather if known.
func aroundLines(d JournalDay) []string {
	var out []string
	told := map[string]bool{}
	for _, w := range d.Weather {
		told[w.Place] = true
		out = append(out, w.line())
	}
	for _, p := range d.Places {
		if !told[p.Name] {
			out = append(out, p.Name)
		}
	}
	return out
}

// FoundPlace is a town the search knows.
type FoundPlace struct {
	Name   string  `json:"name"`
	Region string  `json:"region,omitempty"`
	Lat    float64 `json:"lat"`
	Lon    float64 `json:"lon"`
}

// searchPlaces looks a town up by name. What was typed is sent to
// Open-Meteo, so it runs when asked to and not as somebody types.
func searchPlaces(name, lang string) ([]FoundPlace, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, usageErr("", "which town?")
	}
	if loadJournalStyle().SkipWeather {
		return nil, fail("daybook journal style --weather on", "the weather is switched off, and with it the search for towns.")
	}
	// A name is found in the language it is asked in, so one typed in Chinese
	// is looked up in Chinese whatever the page's language.
	if lang != "zh" {
		lang = "en"
	}
	if strings.ContainsFunc(name, func(r rune) bool { return unicode.Is(unicode.Han, r) }) {
		lang = "zh"
	}
	var out struct {
		Results []struct {
			Name    string  `json:"name"`
			Lat     float64 `json:"latitude"`
			Lon     float64 `json:"longitude"`
			Country string  `json:"country"`
			Admin1  string  `json:"admin1"`
		} `json:"results"`
	}
	if err := weatherGet(placeSearchURL, url.Values{"name": {cut(name, maxPlaceName)}, "count": {"6"}, "language": {lang}}, &out); err != nil {
		return nil, err
	}
	found := []FoundPlace{}
	for _, r := range out.Results {
		var region []string
		for _, s := range []string{r.Admin1, r.Country} {
			if s != "" && s != r.Name {
				region = append(region, s)
			}
		}
		found = append(found, FoundPlace{Name: r.Name, Region: strings.Join(region, ", "), Lat: roundTo(r.Lat, 2), Lon: roundTo(r.Lon, 2)})
	}
	return found, nil
}

func placeRoutes(mux *hubMux) {
	day := func(w http.ResponseWriter, r *http.Request, work func(date string) error) {
		date, err := journalDate(r.PathValue("date"))
		if err == nil {
			err = work(date)
		}
		if err != nil {
			sendErr(w, err)
			return
		}
		sendJSON(w, 200, map[string]any{"ok": true, "day": readJournalDay(date, requestBase(r, loadConfig()))})
	}
	mux.scoped("POST /api/journal/{date}/places", "journal:write", func(w http.ResponseWriter, r *http.Request) {
		day(w, r, func(date string) error {
			var p Place
			if err := readBody(r, &p); err != nil {
				return err
			}
			return addDayPlace(date, &p, actorOf(r))
		})
	})
	mux.scoped("POST /api/journal/{date}/weather", "journal:write", func(w http.ResponseWriter, r *http.Request) {
		day(w, r, refreshWeather)
	})
	mux.scoped("GET /api/journal-places", "journal:read", func(w http.ResponseWriter, r *http.Request) {
		sendJSON(w, 200, map[string]any{"places": knownPlaces(), "weather": !loadJournalStyle().SkipWeather})
	})
	mux.scoped("GET /api/journal-places/search", "journal:write", func(w http.ResponseWriter, r *http.Request) {
		found, err := searchPlaces(r.URL.Query().Get("q"), r.URL.Query().Get("lang"))
		if err != nil {
			sendErr(w, err)
			return
		}
		sendJSON(w, 200, map[string]any{"places": found})
	})
	// Taking away is the user's, on the page, as with the rest of the journal.
	mux.HandleFunc("DELETE /api/journal/{date}/places", func(w http.ResponseWriter, r *http.Request) {
		day(w, r, func(date string) error { return removeDayPlace(date, r.URL.Query().Get("name")) })
	})
	mux.HandleFunc("DELETE /api/journal-places", func(w http.ResponseWriter, r *http.Request) {
		if err := forgetPlace(r.URL.Query().Get("name")); err != nil {
			sendErr(w, err)
			return
		}
		sendJSON(w, 200, map[string]any{"ok": true, "places": knownPlaces()})
	})
}
