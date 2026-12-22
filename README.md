# Cleaning in Place Log

Records cleaning in place (CIP) runs of tanks, lines and fillers, compares every step with the approved program, and answers one question before each batch: was this vessel clean enough for this change of product?

**Status:** compiled with Go 1.27.5 and checked on Windows on 22 December 2026 by an automated run
through its pages, forms and API with test data, and by unit tests for contact time, rinse limits, changeover
rules and withdrawn proof. It has not been used in production and was not tested with a real CIP unit,
controller or recorder. See [Limits](#limits).

## Features

- **Vessel board**: clean, dirty, in use, being cleaned or waiting for review, with the time that is left before the vessel must be cleaned or loses its clean status.
- **Changeover rules**: no cleaning, rinse, wash or full, by product, by family and by a family-to-family table. Limit for batches in a row without cleaning.
- **Programs with versions**: steps with contact time, temperature, conductivity and flow, checks after the cleaning, approval by a second person.
- **Step results** typed in by the operator or calculated from a recorder trace (CSV import or API), with a chart.
- **Checks**: visual, swabs and measured values, with repeats. Late results such as cultures may follow after the release.
- **Review**: every finding is listed. A release in spite of findings needs a written reason. The person who ran the cleaning cannot release it.
- **Start of a batch** is refused when the vessel is not proven clean. A quality reviewer can record an exception, which stays visible.
- **Proof list**: each batch with the batch before it, the level that was needed, the cleaning behind it and both hold times. CSV export and print.
- **Withdrawn releases**: when a late result fails, the release is withdrawn and the batches that relied on it are listed.
- **Reports**: batches with valid proof, right first time, time over the program, liquid moved, frequent findings.

## How it works

1. A quality reviewer adds product families, products and vessels, and writes programs. Another reviewer approves them.
2. The operator finishes the batch. The vessel is dirty and the dirty hold time runs.
3. The operator starts a cleaning, records the steps or imports the trace, finishes the run and records the checks.
4. A reviewer releases or fails the cleaning.
5. The next batch starts if the cleaning fits the change of product and the clean hold time is not over.

## Rules and formulas

- The levels are ordered: no cleaning, rinse, wash, full. A higher level satisfies a lower one.
- Level needed: same product, else the family-to-family table, else same family or other family. After opening the vessel its own rule applies. The first use in the log needs the level for another family.
- The check goes back from the last batch to the last batch that started with full proof. If a batch started by exception or without cleaning, the product before it still counts.
- The level that was needed and the cleaning behind it are stored with the batch. Later rule changes do not rewrite them.
- Contact time from a trace: the interval between two values of the same step counts if both are inside all limits and the interval is not longer than the longest gap (60 s at the start, can be changed).
- The highest conductivity of a rinse applies to its last value, because a rinse starts with detergent in the pipe.
- Typed values: the lowest or highest value of the step must be inside the limits for the whole time.
- Flow limit = the higher of the program step and the vessel. Speed in the pipe = flow ÷ 3600 ÷ (π ÷ 4 × diameter²), in m/s with the diameter in m.
- Liquid moved = average flow × minutes ÷ 60. For typed steps the lowest flow is used, so the figure is too low rather than too high.
- Dirty hold = start of the first cleaning after the batch − end of the batch. Clean hold = start of the batch − end of the cleaning.
- Batches with valid proof = proven ÷ batches that needed a cleaning × 100. Right first time = released without a finding, not withdrawn and not a repeat ÷ cleanings decided × 100.
- One CIP unit cleans one vessel at a time.

<!-- included -->
## Included in the application

- Setup page that creates the first administrator with a one-time code from the console
- Users with four roles, password change and an administrator page to manage them
- API tokens with their own role, which can be revoked at any time
- Audit trail of changes, with who, when and what
- Download of a backup of all records from the browser
- Pages that adapt to phones, tablets and wide screens, and a print layout
- One program file with all pages inside: no database server, no Node.js, no Docker, no third-party packages
<!-- /included -->

## Run

Needs Go 1.24 or later and nothing else.

    go run .

Open http://127.0.0.1:8058 and enter the setup code printed in the terminal.

| Variable | Default | Meaning |
|---|---|---|
| `ADDR` | `127.0.0.1:8058` | listen address |
| `DATA_DIR` | `data` | data folder; one running copy per folder |
| `TLS_CERT`, `TLS_KEY` | – | serve HTTPS |
| `COOKIE_SECURE` | – | set to `true` behind an HTTPS proxy |

## Recorder file

CSV with a line of column names. `time` and `step` are needed, `temperature`, `conductivity` and `flow` are optional.
Semicolons and decimal commas are accepted. A file can have 15,000 lines.

    time,step,temperature,conductivity,flow
    2026-03-02 14:00:00,1,22.4,0.6,21.0
    2026-03-02 14:00:30,1,22.5,0.6,21.2
    2026-03-02 14:03:30,2,76.1,48.0,20.8

`step` is the number of the step in the program. Units: °C, mS/cm, m³/h. An empty cell means that the signal was not
recorded; a step with a limit for it then does not pass. Times without a zone are local times of the server.

<!-- pages -->
## Pages

| Page | Address | Lowest role |
|---|---|---|
| Vessel board | `/dashboard` | Viewer |
| Cleanings | `/cleanings` | Viewer |
| Batches and proof | `/batches` | Viewer |
| Vessels | `/vessels` | Viewer |
| Programs | `/programs` | Viewer |
| Products | `/products` | Viewer |
| Changeover rules | `/rules` | Viewer |
| Reports | `/reports` | Viewer |
| Users | `/admin/users` | Administrator |
| API tokens | `/admin/tokens` | Administrator |
| Audit trail | `/admin/audit` | Administrator |
| Download backup | `/admin/backup` | Administrator |
| Public start page | `/` | none |
| Health check | `/healthz` | none |
<!-- /pages -->

## Roles

| Role | Can do |
|---|---|
| Viewer | see everything, export, print |
| Operator | start and finish batches and cleanings, record steps and checks, import traces, record that a vessel was opened |
| Quality reviewer | master data, programs, rules, release, fail and withdraw cleanings, record exceptions, make a batch void |
| Administrator | also users, API tokens, audit trail, backup |

## API

Create a token under API tokens. A controller or gateway can report a cleaning and ask for clearance.

    TOKEN=...
    BASE=http://127.0.0.1:8058/api/v1

    # may this product go into this vessel now?
    curl "$BASE/vessels/T-101/clearance?product=MLK-1" -H "Authorization: Bearer $TOKEN"

    # start a cleaning, send values, finish it (started_at is optional)
    curl -X POST $BASE/cleanings -H "Authorization: Bearer $TOKEN" -d '{"vessel":"T-101","program":"FULL-T"}'
    curl -X POST $BASE/cleanings/12/samples -H "Authorization: Bearer $TOKEN" \
      -d '{"values":[{"at":"2026-03-02T14:00:00Z","step":1,"temperature":22.4,"conductivity":0.6,"flow":21}]}'
    curl -X POST $BASE/cleanings/12/finish -H "Authorization: Bearer $TOKEN"

    # steps, findings and late results of a cleaning
    curl $BASE/cleanings/12 -H "Authorization: Bearer $TOKEN"

    # batches
    curl -X POST $BASE/batches -H "Authorization: Bearer $TOKEN" -d '{"number":"B-100","vessel":"T-101","product":"MLK-1"}'
    curl -X POST $BASE/batches/7/end -H "Authorization: Bearer $TOKEN"

Values with the same second replace each other, so a block can be sent again. Send blocks of a minute or more rather than
single values. Refused requests return 422 with `{"error":"..."}`.

<!-- endpoints -->
### All API endpoints

| Method | Address | Lowest role |
|---|---|---|
| GET | `/api/v1/vessels` | Viewer |
| GET | `/api/v1/vessels/{code}/clearance` | Viewer |
| POST | `/api/v1/batches` | Operator |
| POST | `/api/v1/batches/{id}/end` | Operator |
| POST | `/api/v1/cleanings` | Operator |
| GET | `/api/v1/cleanings/{id}` | Viewer |
| POST | `/api/v1/cleanings/{id}/samples` | Operator |
| POST | `/api/v1/cleanings/{id}/finish` | Operator |
<!-- /endpoints -->

## Limits

- The application does not control valves, pumps or a CIP unit, and has no driver for controllers. The clearance answer is information. It is not a safety function and must not be the only thing that keeps cleaning liquid out of product.
- The levels and hold times it starts with are examples. Take yours from your own cleaning validation and hazard analysis, and check them against the rules that apply to you, such as Regulation (EC) No 852/2004 for food in the EU or 21 CFR Part 211 for medicines in the USA.
- It is not validated software and does not claim to meet 21 CFR Part 11 or EU GMP Annex 11. A release is recorded with the signed-in user, without a second password.
- It works with conductivity, not with concentration. The curve of your detergent is not stored.
- Events of a vessel are recorded in their order. A batch cannot be inserted before an event that is already in the log.
- It does not send email or messages, and it does not block batches when a proof is withdrawn. It lists them.
- One server with one data folder. There is no synchronisation between sites.

<!-- zenvosoft -->
## Data and security

- Data is stored in the data folder. Every change is written to disk before it is confirmed, and replayed after a crash.
- Passwords are stored as salted PBKDF2-SHA256 hashes with 600,000 rounds. API tokens are stored as hashes only.
- Sign-in is blocked for a few minutes after repeated wrong passwords, and sessions end after 12 hours.
- Forms are protected against cross-site requests, and pages are sent with a content security policy.
- The server listens on this computer only until you change `ADDR`. Turn on HTTPS before you use it over a network.
- To restore the records, save the backup as `snapshot.json` in an empty data folder and start the application. Files that the application keeps outside its records, where it has any, must be copied separately.

## Project layout

    main.go                 settings and start
    internal/domain/        records, business rules and calculations
    internal/handlers/      pages, forms, CSV exports and JSON API
    internal/platform/      storage, sign-in, audit trail and web server
    ui/templates/           HTML pages
    ui/static/              styles

Build one program file with `go build -trimpath -o bin/ .`

## About Zenvosoft

[Zenvosoft](https://www.zenvosoft.com) provides engineering and technology services for small and medium
businesses, with 20+ years of experience in software, automation and IT projects. We start with the work
your team does today, agree on a measurable result, and hand over code and documentation your team can maintain.

**What we do**

- [AI engineering](https://www.zenvosoft.com/services/ai-solutions)
- [Factory automation](https://www.zenvosoft.com/services/factory-automation)
- [Custom software](https://www.zenvosoft.com/services/custom-software-development)
- [Business automation](https://www.zenvosoft.com/services/business-process-automation)
- [Cloud and DevOps](https://www.zenvosoft.com/services/cloud-devops)
- [Data and analytics](https://www.zenvosoft.com/services/data-engineering-analytics)
- [Managed IT and security](https://www.zenvosoft.com/services/managed-it-cybersecurity)
- [Digital platforms](https://www.zenvosoft.com/services/commerce-digital-platforms)
- [SEO, technical SEO and AEO](https://www.zenvosoft.com/services/seo-technical-seo-aeo)

## Contact

Do you want this application adapted to your site, connected to your machines or ERP, or installed for you?

- Contact page: https://www.zenvosoft.com/contact
- Email: [hello@zenvosoft.com](mailto:hello@zenvosoft.com)
- Website: https://www.zenvosoft.com

## Contributors

Designed, written and maintained by **Zenvosoft**.

Copyright 2026 Zenvosoft.
<!-- /zenvosoft -->
