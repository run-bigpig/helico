package core

import (
	"regexp"
	"strconv"
	"strings"
	"time"
)

var clientZoneOffset = regexp.MustCompile(`^([+−-])([01][0-9]|2[0-3])(?::?([0-5][0-9]))?$`)
var clientZoneName = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_+-]*(/[A-Za-z0-9_+-]+)*$`)

// IANA names whose canonical spelling is not regular title case or covered
// by the abbreviation prefixes below. time.LoadLocation resolves the aliases.
var clientZoneSpelling = map[string]string{
	"africa/dar_es_salaam":             "Africa/Dar_es_Salaam",
	"america/argentina/comodrivadavia": "America/Argentina/ComodRivadavia",
	"america/knox_in":                  "America/Knox_IN",
	"america/port-au-prince":           "America/Port-au-Prince",
	"america/port_of_spain":            "America/Port_of_Spain",
	"antarctica/dumontdurville":        "Antarctica/DumontDUrville",
	"antarctica/mcmurdo":               "Antarctica/McMurdo",
	"australia/act":                    "Australia/ACT",
	"australia/lhi":                    "Australia/LHI",
	"australia/nsw":                    "Australia/NSW",
	"brazil/denoronha":                 "Brazil/DeNoronha",
	"chile/easterisland":               "Chile/EasterIsland",
	"europe/isle_of_man":               "Europe/Isle_of_Man",
	"gb-eire":                          "GB-Eire",
	"mexico/bajanorte":                 "Mexico/BajaNorte",
	"mexico/bajasur":                   "Mexico/BajaSur",
}

func loadClientTimeZone(zone string) *time.Location {
	if parts := clientZoneOffset.FindStringSubmatch(zone); parts != nil {
		hours, _ := strconv.Atoi(parts[2])
		minutes, _ := strconv.Atoi(parts[3])
		seconds := hours*3600 + minutes*60
		if parts[1] != "+" {
			seconds = -seconds
		}
		return time.FixedZone(zone, seconds)
	}
	if !clientZoneName.MatchString(zone) {
		return nil
	}
	name := strings.ToLower(zone)
	region, place, hasRegion := strings.Cut(name, "/")
	switch region {
	case "local", "localtime", "posix", "posixrules", "right":
		return nil
	}
	// Intl accepts mixed-case names, whereas Go's IANA lookup is case sensitive.
	// Preserve an exact spelling first so new canonical names also work.
	if location, err := time.LoadLocation(zone); err == nil {
		return location
	}
	if canonical, ok := clientZoneSpelling[name]; ok {
		name = canonical
	} else if !hasRegion {
		if location, err := time.LoadLocation(strings.ToUpper(name)); err == nil {
			return location
		}
		name = titleCaseTimeZone(name)
	} else if region == "etc" && (strings.HasPrefix(place, "gmt") || place == "uct" || place == "utc") {
		name = "Etc/" + strings.ToUpper(place)
	} else {
		name = titleCaseTimeZone(name)
		if region == "us" {
			name = "US/" + name[len("Us/"):]
		}
	}
	location, _ := time.LoadLocation(name)
	return location
}

func titleCaseTimeZone(name string) string {
	title := []byte(name)
	upper := true
	for i, character := range title {
		if upper && character >= 'a' && character <= 'z' {
			title[i] = character - 'a' + 'A'
		}
		upper = character == '/' || character == '_' || character == '-'
	}
	return string(title)
}
