---
title: Office
description: "Watch your agents work as people in a 3D office building: each one walks to the room that fits what it is doing, and one line says what it is on."
order: 5
---

The dashboard's **Office** page shows your team as people in a small office building, drawn the way an architect presents a floor plan in 3D. When an agent works, it walks to the room that fits what it's doing, sits down and works there, then moves on. When it has nothing to do, it rests in the lounge.

The building is a 20 by 12 metre floor with eight rooms either side of a corridor. Walls are cut at 1.2 metres so you look into the rooms from above, with windows along the outside walls and glass fronts on the meeting room and the manager's office. Floors are wood, carpet in the lounge and meeting room, stone and concrete; furniture is at human scale, and soft sun and sky light cast shadows. Each agent is a person with a shirt colour of its own, and each room is tagged with its name and floor area.

Open it at `http://127.0.0.1:8484/app/#/office`, or pick **Office** in the dashboard's menu. It needs nothing extra: any `hk serve` with an `http` section has it. See [Dashboard](dashboard.md).

## The rooms

| Room | An agent goes there when it is |
|---|---|
| Lounge | Free, with nothing to do |
| Desks | Thinking or writing a reply, at its own desk |
| Library | Searching the web, reading a page or a document, looking through its notes or past chats |
| Workshop | Running a command, working on files, using the computer, a paired device or a connected app |
| Planning room | Working on the board, schedules, goals or its to-do list, or saving a note |
| Meeting room | Handing work to another agent (both walk there), or in an online meeting |
| Manager's office | Waiting for your approval or your answer |
| Mail room | Sending a reply, a message, a file or an email |

A tool that isn't in the table counts as work at the desk. Rooms come from what an agent is doing, never from its name, so the floor works for any team, whatever you call your agents.

A few things make it read like an office rather than a log:

- **A hand-off is a meeting.** When one agent hands a task to another, both walk to the meeting room. The one that handed it over then waits at its desk for the report, and when the report comes back they meet again for a moment. A hand-off that needs your approval waits in the manager's office first; the helper only gets up once you say yes.
- **Quick calls still show.** A tool call keeps its room for a few seconds, so an agent that adds a board card in a split second still visibly stops by the planning room.
- **Nobody sprints.** Someone who just sat down stays a couple of seconds before the next move.

## Looking around

Drag to turn the building, and scroll or pinch to zoom in. **Reset view** puts the camera back. On a phone the building starts turned so its long side runs down the screen and seen more from above, and one finger turns it while two fingers zoom.

The page draws the office with WebGL, which every current browser has. A browser without it still gets **Who is where** in words.

## What you can see

Hover over a person, or tap them on a phone, for one line: the chat's title when it has one, and what the agent is doing, such as `Weekly report: Searching the web`. **Who is where** under the floor says the same for everyone, in words.

That line is the limit. The page never shows message text, what a tool read or wrote, a command, a search query, a file's contents, secrets, or money and bank figures. A chat's title shows only when a model or you gave it one, because the default title is the start of the first message.

## Light on your computer

The page is meant to stay open all day. It holds one event stream. It draws only while someone walks or you move the camera, and a couple of times a second while people sit and work; the shadows are worked out again only when someone has moved. In a background tab nothing is drawn, and when you come back everyone is already where they were going. It uses no 3D library: the whole page is one small file in the binary, and all its shapes are simple boxes, cylinders and spheres drawn for Habakkuk.

## For developers

The page reads `GET /api/office/live`, which streams the whole floor as Server-Sent Events whenever someone moves; `GET /api/office` answers the same once. Both need the dashboard token. See [HTTP API](../reference/api.md#office).

The mapping lives in two small tables at the top of `internal/channel/web/office.go`: `officeRooms` (the rooms and what each means) and `officeTools` (which tool goes to which room, and the line it shows). A name that ends in `*` matches every tool that starts with the rest, and the first match wins. Change a room or a line there; the tests check that every tool goes to a room that exists and that no entry is hidden behind an earlier pattern.
