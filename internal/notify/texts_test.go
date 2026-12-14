package notify

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"testing"
)

// verbs lists the fmt verbs a template uses, keyed by the 1-based value each one reads, so a
// translation may reorder values with %[n]d as long as it reads the same values the same way.
func verbs(tmpl string) (map[int]byte, error) {
	out := map[int]byte{}
	arg := 1
	for i := 0; i < len(tmpl); i++ {
		if tmpl[i] != '%' {
			continue
		}
		i++
		if i < len(tmpl) && tmpl[i] == '%' {
			continue
		}
		for i < len(tmpl) && (tmpl[i] == '.' || tmpl[i] == '+' || tmpl[i] == '-' || tmpl[i] == ' ' || tmpl[i] == '#' || (tmpl[i] >= '0' && tmpl[i] <= '9')) {
			i++
		}
		if i < len(tmpl) && tmpl[i] == '[' {
			end := i + 1
			for end < len(tmpl) && tmpl[end] != ']' {
				end++
			}
			n, err := strconv.Atoi(tmpl[i+1 : end])
			if err != nil || end == len(tmpl) {
				return nil, fmt.Errorf("bad index in %q", tmpl)
			}
			arg, i = n, end+1
			for i < len(tmpl) && (tmpl[i] == '.' || (tmpl[i] >= '0' && tmpl[i] <= '9')) {
				i++
			}
		}
		if i >= len(tmpl) {
			return nil, fmt.Errorf("dangling %% in %q", tmpl)
		}
		if prev, ok := out[arg]; ok && prev != tmpl[i] {
			return nil, fmt.Errorf("value %d read as %%%c and %%%c in %q", arg, prev, tmpl[i], tmpl)
		}
		out[arg] = tmpl[i]
		arg++
	}
	return out, nil
}

func sameVerbs(t *testing.T, where, en, tr string) {
	t.Helper()
	a, errA := verbs(en)
	b, errB := verbs(tr)
	if errA != nil || errB != nil {
		t.Errorf("%s: %v %v", where, errA, errB)
		return
	}
	if !maps.Equal(a, b) {
		t.Errorf("%s: %q takes %v, English %q takes %v", where, tr, b, en, a)
	}
}

func TestTranslationsMatchEnglish(t *testing.T) {
	if len(Languages) < 2 || Languages[0] != "en" {
		t.Fatalf("languages %v", Languages)
	}
	en := catalogTexts["en"]
	for _, lang := range Languages[1:] {
		for typ, e := range en {
			tx, ok := catalogTexts[lang][typ]
			if !ok || tx.title == "" || tx.body == "" {
				t.Errorf("%s/%s: missing", lang, typ)
				continue
			}
			sameVerbs(t, lang+"/"+typ+".title", e.title, tx.title)
			sameVerbs(t, lang+"/"+typ+".body", e.body, tx.body)
		}
		for typ := range catalogTexts[lang] {
			if _, ok := en[typ]; !ok {
				t.Errorf("%s/%s: not in English", lang, typ)
			}
		}
		if got, want := slices.Sorted(maps.Keys(extraTexts[lang])), slices.Sorted(maps.Keys(extraTexts["en"])); !slices.Equal(got, want) {
			t.Errorf("%s extra keys %v, English %v", lang, got, want)
		}
		for k, v := range extraTexts["en"] {
			if k != "thousands" {
				sameVerbs(t, lang+"/extra."+k, v, extraTexts[lang][k])
			}
		}
		if got, want := slices.Sorted(maps.Keys(paramLabels[lang])), slices.Sorted(maps.Keys(paramLabels["en"])); !slices.Equal(got, want) {
			t.Errorf("%s param keys %v, English %v", lang, got, want)
		}
	}
}

func TestVerbs(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want map[int]byte
	}{
		{"%d%% in %s", map[int]byte{1: 'd', 2: 's'}},
		{"%[2]d dakikada %[1]s km%[3]s.", map[int]byte{1: 's', 2: 'd', 3: 's'}},
		{" (%.0f km)", map[int]byte{1: 'f'}},
		{"%%%d", map[int]byte{1: 'd'}},
	} {
		if got, err := verbs(tc.in); err != nil || !maps.Equal(got, tc.want) {
			t.Errorf("%q: %v %v", tc.in, got, err)
		}
	}
}
