package domain

import (
	"reflect"
	"testing"
)

func TestParseArtists(t *testing.T) {
	tests := []struct {
		name   string
		input  string
		extras []string
		want   []string
	}{
		{
			name:  "empty",
			input: "",
			want:  nil,
		},
		{
			name:  "tyler the creator",
			input: "Tyler, The Creator",
			want:  []string{"Tyler, The Creator"},
		},
		{
			name:  "tyler with guest",
			input: "Tyler, The Creator, Frank Ocean",
			want:  []string{"Tyler, The Creator", "Frank Ocean"},
		},
		{
			name:  "black country new road",
			input: "Black Country, New Road",
			want:  []string{"Black Country, New Road"},
		},
		{
			name:  "russian comma band",
			input: "нееет, ты что",
			want:  []string{"нееет, ты что"},
		},
		{
			name:  "te dni proshli",
			input: "Те Дни Прошли, Их Не Вернуть",
			want:  []string{"Те Дни Прошли, Их Не Вернуть"},
		},
		{
			name:  "grover washington jr with bill withers",
			input: "Grover Washington, Jr., Bill Withers",
			want:  []string{"Grover Washington, Jr.", "Bill Withers"},
		},
		{
			name:  "joey valence and brae with z-trip",
			input: "Joey Valence & Brae, Z-Trip",
			want:  []string{"Joey Valence & Brae", "Z-Trip"},
		},
		{
			name:  "the mamas and the papas",
			input: "The Mamas & The Papas",
			want:  []string{"The Mamas & The Papas"},
		},
		{
			name:  "john plus jane q public",
			input: "John + Jane Q. Public",
			want:  []string{"John + Jane Q. Public"},
		},
		{
			name:  "young p&h no spaces around amp",
			input: "ЗАМАЙ, Слава КПСС, Young P&H",
			want:  []string{"ЗАМАЙ", "Слава КПСС", "Young P&H"},
		},
		{
			name:  "no space after comma",
			input: "ежемесячные,щёголь",
			want:  []string{"ежемесячные", "щёголь"},
		},
		{
			name:  "no space after comma latin",
			input: "ежемесячные,pyrokinesis",
			want:  []string{"ежемесячные", "pyrokinesis"},
		},
		{
			name:  "ampersand separator",
			input: "Слава КПСС & ЗАМАЙ",
			want:  []string{"Слава КПСС", "ЗАМАЙ"},
		},
		{
			name:  "slash separator",
			input: "Озёра/Husky",
			want:  []string{"Озёра", "Husky"},
		},
		{
			name:  "x separator",
			input: "S3RL x LIDA",
			want:  []string{"S3RL", "LIDA"},
		},
		{
			name:  "charli xcx untouched",
			input: "Charli XCX",
			want:  []string{"Charli XCX"},
		},
		{
			name:  "feat inline",
			input: "Gorillaz feat. De La Soul",
			want:  []string{"Gorillaz", "De La Soul"},
		},
		{
			name:  "feat bracketed",
			input: "ежемесячные (feat. Птаха, АнальгиН)",
			want:  []string{"ежемесячные", "Птаха", "АнальгиН"},
		},
		{
			name:  "pri uch russian",
			input: "Слава КПСС при уч. Овсянкин",
			want:  []string{"Слава КПСС", "Овсянкин"},
		},
		{
			name:   "custom extra exception",
			input:  "Foo, Bar, Baz",
			extras: []string{"Foo, Bar"},
			want:   []string{"Foo, Bar", "Baz"},
		},
		{
			name:  "dedupe case insensitive",
			input: "MF DOOM, mf doom, Madlib",
			want:  []string{"MF DOOM", "Madlib"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := ParseArtists(tc.input, tc.extras)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("ParseArtists(%q) = %#v, want %#v", tc.input, got, tc.want)
			}
		})
	}
}
