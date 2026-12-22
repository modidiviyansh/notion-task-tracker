package docs

import (
	"strings"

	"updesk/internal/core"
)

type starter struct {
	Key, Name   string
	title, body string // {date} becomes today's date
}

var starters = []starter{
	{Key: "", Name: "Blank"},
	{Key: "meeting", Name: "Meeting note", title: "Meeting note, {date}", body: `**Date:** {date}
**People:** 

## Agenda

- 

## Notes

## Decisions

- 

## Actions

- [ ] What, who, by when
`},
	{Key: "how-to", Name: "How-to", title: "How to ", body: `**Use this when:** 

## Before you start

- 

## Steps

1. 

## Check it worked

## If something goes wrong
`},
	{Key: "spec", Name: "Spec", title: "Spec: ", body: `## Problem

Who is stuck, and on what?

## Done looks like

- 

## Out of scope

- 

## Plan

1. 

## Open questions

- 
`},
}

// startWith returns the starter's title and body for today.
func (d *docs) startWith(key string) (string, string) {
	for _, s := range starters {
		if s.Key == key {
			date := core.FormatDate(d.app.Today(), d.app.Now())
			return fill(s.title, date), fill(s.body, date)
		}
	}
	return "", ""
}

func fill(s, date string) string { return strings.ReplaceAll(s, "{date}", date) }
