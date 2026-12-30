// Command postmangen writes the Postman collection and environment for the local stack
// (api/postman, `make postman`): every feature step by step, in the order of the end-to-end test,
// through the BFFs as the apps and the ops console call them. Edit the steps here, not the JSON.
//
// The collection runs whole in Postman's Collection Runner or with Newman (`make postman-run`)
// against `make dev-up` and `make driver-phone`; each request can also be sent on its own once the
// requests before it have run. docs/06-delivery/local-stack.md explains how to use it.
package main

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"

	"github.com/google/uuid"
	"github.com/uber/h3-go/v4"
)

// The trip: a short road route in central Kuala Lumpur (305 m), points snapped to the road so the
// drive's trace map-matches for the final fare. The second ride starts at the first's drop-off.
const (
	pickupLat, pickupLng   = 3.152341, 101.704606
	dropoffLat, dropoffLng = 3.151217, 101.703477
	dropoff2Lat            = 3.151817
	dropoff2Lng            = 101.702877
)

var ns = uuid.MustParse("6f1d1c55-8f6e-4f35-9a55-2a2f8f1d0c01")

type req struct {
	Name, Desc  string
	Method, URL string
	App         string // rider or driver: app headers and the app's token
	Staff       string // a devidp login: the console's session cookie and CSRF token
	Header      [][2]string
	Body        string      // raw JSON
	Raw         string      // raw body of the type in Header
	Form        [][2]string // x-www-form-urlencoded
	Pre, Test   []string
	NoRedirect  bool
}

type folder struct {
	Name, Desc string
	Items      []req
}

func main() {
	out := flag.String("out", "api/postman", "output directory")
	flag.Parse()
	cell, err := h3.LatLngToCell(h3.LatLng{Lat: pickupLat, Lng: pickupLng}, 8)
	if err != nil {
		log.Fatal(err)
	}
	coll := collection(folders())
	env := environment(cell.String())
	write(filepath.Join(*out, "go-local.postman_collection.json"), coll)
	write(filepath.Join(*out, "go-local.postman_environment.json"), env)
}

func write(path string, v any) {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		log.Fatal(err)
	}
	if err := os.WriteFile(path, append(b, '\n'), 0o644); err != nil {
		log.Fatal(err)
	}
}

// ---------------------------------------------------------------- script helpers

func status(code int) string {
	return fmt.Sprintf("pm.test(\"answers %d\", () => pm.response.to.have.status(%d));", code, code)
}

func problem(code int, typ string) []string {
	return []string{status(code),
		fmt.Sprintf("pm.test(\"problem %s\", () => pm.expect(pm.response.json().type).to.eql(%q));", lastPart(typ), typ)}
}

func lastPart(s string) string { return s[strings.LastIndex(s, "/")+1:] }

const parse = "let j = {}; try { j = pm.response.json(); } catch (e) {}"

func save(name, expr string) string {
	return fmt.Sprintf("pm.collectionVariables.set(%q, %s);", name, expr)
}

func check(desc, expr string) string {
	return fmt.Sprintf("pm.test(%q, () => pm.expect(%s).to.be.true);", desc, expr)
}

// ok answers with code and keeps j, then the checks and saves.
func ok(code int, lines ...string) []string {
	return append([]string{status(code), parse}, lines...)
}

// poll sends the request again, once a second up to 30 times, until cond holds on a 200 (the
// Runner and Newman only; a request sent by hand checks once), then runs then.
func poll(desc, cond string, then ...string) []string {
	return []string{parse,
		"const done = pm.response.code === 200 && (" + cond + ");",
		"const tries = Number(pm.collectionVariables.get(\"_tries\") || 0);",
		"if (!done && tries < 30) {",
		"  pm.collectionVariables.set(\"_tries\", tries + 1);",
		"  postman.setNextRequest(pm.info.requestId); // ask again in a second",
		"  setTimeout(() => {}, 1000);",
		"} else {",
		"  pm.collectionVariables.set(\"_tries\", 0);",
		fmt.Sprintf("  pm.test(%q, () => pm.expect(done, \"after \" + tries + \" retries\").to.be.true);", desc),
		"  if (done) {", "    " + strings.Join(then, "\n    "), "  }",
		"}"}
}

// today and monday set {{today}} and {{monday}} as Malaysian dates (UTC+8).
var dates = []string{
	"const myt = new Date(Date.now() + 8 * 3600e3);",
	"pm.collectionVariables.set(\"today\", myt.toISOString().slice(0, 10));",
	"const mon = new Date(myt); mon.setUTCDate(myt.getUTCDate() - ((myt.getUTCDay() + 6) % 7));",
	"pm.collectionVariables.set(\"monday\", mon.toISOString().slice(0, 10));",
}

func digits(n int) string {
	return fmt.Sprintf("String(Math.floor(Math.random() * 1e%d)).padStart(%d, \"0\")", n, n)
}

// ---------------------------------------------------------------- the steps

func folders() []folder {
	return []folder{
		{"00 Setup", "Checks every service answers, then signs in every staff login once through devidp (the stand-in staff IdP), keeping each session's cookie and CSRF token. Run this folder before any ops request.", []req{
			{Name: "All services ready", Method: "GET", URL: "http://localhost:8400/.well-known/openid-configuration",
				Desc: "devidp's discovery document, and from the test script each service's admin /readyz.",
				Test: append([]string{status(200)}, readyChecks()...)},
			{Name: "Staff sign-in 1: start at ops-bff", Method: "GET", NoRedirect: true,
				URL:  "{{ops}}/auth/login?login_hint={{_staff_login}}&return_to=/queue",
				Desc: "Loops over {{staff_logins}} in the Runner: ops-bff redirects to devidp with PKCE and a nonce.",
				Pre: []string{"let q = JSON.parse(pm.collectionVariables.get(\"_staff_queue\") || \"[]\");",
					"if (!q.length) q = pm.environment.get(\"staff_logins\").split(\",\");",
					"pm.collectionVariables.set(\"_staff_login\", q.shift());",
					"pm.collectionVariables.set(\"_staff_queue\", JSON.stringify(q));"},
				Test: []string{status(302), save("_next", "pm.response.headers.get(\"Location\")")}},
			{Name: "Staff sign-in 2: devidp signs the login in", Method: "GET", URL: "{{_next}}", NoRedirect: true,
				Test: []string{status(302), save("_next", "pm.response.headers.get(\"Location\")")}},
			{Name: "Staff sign-in 3: ops-bff callback sets the session", Method: "GET", URL: "{{_next}}", NoRedirect: true,
				Test: []string{status(302),
					"const c = pm.response.headers.all().filter(h => h.key.toLowerCase() === \"set-cookie\").map(h => h.value.split(\";\")[0]).find(v => v.startsWith(\"__Host-rh_ops=\"));",
					check("session cookie set", "!!c"),
					"pm.collectionVariables.set(\"staff_\" + pm.collectionVariables.get(\"_staff_login\") + \"_cookie\", c);"}},
			{Name: "Staff sign-in 4: who am I, and the CSRF token", Method: "GET", URL: "{{ops}}/me",
				Pre: []string{"pm.request.headers.upsert({ key: \"Cookie\", value: pm.collectionVariables.get(\"staff_\" + pm.collectionVariables.get(\"_staff_login\") + \"_cookie\") });"},
				Test: ok(200, "const login = pm.collectionVariables.get(\"_staff_login\");",
					"pm.collectionVariables.set(\"staff_\" + login + \"_csrf\", j.csrf_token);",
					"console.log(\"signed in\", login, j.roles);",
					"if (JSON.parse(pm.collectionVariables.get(\"_staff_queue\") || \"[]\").length) postman.setNextRequest(\"Staff sign-in 1: start at ops-bff\");")},
		}},
		{"01 Driver signs up and onboards", "A new driver signs in by phone OTP, fills in the profile, picks the car from the catalog, and submits the seven documents, each from its photos, for review.", []req{
			{Name: "Driver: start OTP", Method: "POST", URL: "{{driver}}/auth/otp", App: "driver",
				Pre:  []string{save("driver_phone", "\"+60139\" + "+digits(6)), save("driver_device", "\"drv-\" + pm.variables.replaceIn(\"{{$guid}}\").slice(0, 8)")},
				Body: `{"phone": "{{driver_phone}}", "device_id": "{{driver_device}}", "attestation": "{{attestation}}"}`,
				Test: ok(200, save("driver_challenge", "j.challenge_id"))},
			{Name: "Driver: verify OTP", Method: "POST", URL: "{{driver}}/auth/verify", App: "driver",
				Body: `{"challenge_id": "{{driver_challenge}}", "code": "{{otp}}", "device_id": "{{driver_device}}", "device": {"platform": "android", "model": "Pixel 9"}}`,
				Test: ok(200, save("driver_token", "j.access_token"), save("driver_refresh", "j.refresh_token"), save("driver_id", "j.user_id"))},
			{Name: "Driver: profile exists (driver-supply heard of the sign-up)", Method: "GET", URL: "{{driver}}/me", App: "driver",
				Test: poll("driver-supply has the driver", "true")},
			{Name: "Driver: profile", Method: "PUT", URL: "{{driver}}/me/profile", App: "driver",
				Pre:  []string{save("ic_number", digits(12))},
				Body: `{"city": "KUL", "display_name": "Aminah", "legal_name": "Aminah binti Ali", "ic_number": "{{ic_number}}"}`,
				Test: ok(200)},
			{Name: "Driver: find the car model", Method: "GET", URL: "{{driver}}/vehicle-models?q=perodua+myvi", App: "driver",
				Test: ok(200, check("one model", "j.models.length === 1"), save("model_id", "j.models[0].model_id"))},
			{Name: "Driver: colours", Method: "GET", URL: "{{driver}}/colours", App: "driver", Test: ok(200)},
			{Name: "Driver: add the car", Method: "POST", URL: "{{driver}}/vehicles", App: "driver",
				Pre:  []string{save("plate", "\"WXY \" + "+digits(4))},
				Body: `{"plate": "{{plate}}", "model_id": "{{model_id}}", "colour_code": "SILVER", "year": 2023}`,
				Test: ok(201, check("from the catalog", "j.make === \"Perodua\" && j.seats === 4"), save("vehicle_id", "j.vehicle_id"))},
			{Name: "Driver: what each paper needs", Method: "GET", URL: "{{driver}}/document-kinds", App: "driver",
				Test: ok(200, check("seven kinds", "j.kinds.length === 7"),
					"const shots = j.kinds.flatMap(k => k.pages.map((page, i) => ({ kind: k.kind, page, car: k.for_vehicle, ends: k.has_expiry, last: i === k.pages.length - 1 })));",
					save("_shots", "JSON.stringify(shots)"), save("_uploads", "\"[]\""))},
			{Name: "Driver: announce a photo", Method: "POST", URL: "{{driver}}/documents/uploads", App: "driver",
				Desc: "Runs once per photo in the Runner: it answers with a link that takes exactly this photo for five minutes.",
				Pre: []string{"const shots = JSON.parse(pm.collectionVariables.get(\"_shots\") || \"[]\");", "const shot = shots.shift();",
					save("_shot", "JSON.stringify(shot)"), save("_shots", "JSON.stringify(shots)"),
					"const upload = { kind: shot.kind, page: shot.page, size_bytes: " + fmt.Sprint(len(testPhoto)) + ", sha256: \"" + photoSum(hex.EncodeToString) + "\" };",
					"if (shot.car) upload.vehicle_id = pm.collectionVariables.get(\"vehicle_id\");", save("_upload", "JSON.stringify(upload)")},
				Body: "{{_upload}}",
				Test: ok(201, save("_upload_url", "j.url"),
					save("_uploads", "JSON.stringify(JSON.parse(pm.collectionVariables.get(\"_uploads\")).concat(j.upload_id))"))},
			{Name: "Driver: send the photo to the store", Method: "PUT", URL: "{{_upload_url}}", Raw: testPhoto,
				Header: [][2]string{{"Content-Type", "image/jpeg"}, {"X-Amz-Checksum-Sha256", photoSum(base64.StdEncoding.EncodeToString)}},
				Desc:   "Straight to the photo store, without the app's token: the link is the permission.",
				Test: []string{"pm.test(\"200\", () => pm.response.to.have.status(200));",
					"if (!JSON.parse(pm.collectionVariables.get(\"_shot\")).last) postman.setNextRequest(\"Driver: announce a photo\");"}},
			{Name: "Driver: send the paper", Method: "POST", URL: "{{driver}}/documents", App: "driver",
				Desc: "Runs once per paper in the Runner, with the photos of all its pages.",
				Pre: []string{"const shot = JSON.parse(pm.collectionVariables.get(\"_shot\"));",
					"const paper = { kind: shot.kind, upload_ids: JSON.parse(pm.collectionVariables.get(\"_uploads\")) };",
					"if (shot.car) paper.vehicle_id = pm.collectionVariables.get(\"vehicle_id\");",
					"if (shot.ends) paper.expires_on = \"2027-12-31\";", save("_paper", "JSON.stringify(paper)"), save("_uploads", "\"[]\"")},
				Body: "{{_paper}}",
				Test: ok(201, "if (JSON.parse(pm.collectionVariables.get(\"_shots\")).length) postman.setNextRequest(\"Driver: announce a photo\");")},
			{Name: "Driver: submit for review", Method: "POST", URL: "{{driver}}/onboarding/submit", App: "driver", Test: ok(200)},
		}},
		{"02 Ops reviews the documents", "A document reviewer opens the driver and approves each document (audited before and after).", []req{
			{Name: "Reviewer: review queue", Method: "GET", URL: "{{ops}}/review-queue?limit=10", Staff: "reviewer", Test: ok(200)},
			{Name: "Reviewer: the driver and their documents", Method: "GET", URL: "{{ops}}/drivers/{{driver_id}}", Staff: "reviewer",
				Test: ok(200, check("seven documents", "j.documents.length === 7"),
					save("_first_doc", "j.documents[0].document_id"), save("_docs", "JSON.stringify(j.documents.map(d => d.document_id))"))},
			{Name: "Reviewer: the photos of a document", Method: "GET", URL: "{{ops}}/documents/{{_first_doc}}/photos", Staff: "reviewer",
				Desc: "Links for five minutes; the call is audited before a link is made.", Test: ok(200, check("a photo", "j.photos.length > 0"))},
			{Name: "Reviewer: approve a document", Method: "POST", URL: "{{ops}}/documents/{{_doc}}/review", Staff: "reviewer",
				Desc: "Runs once per document in the Runner.",
				Pre: []string{"const docs = JSON.parse(pm.collectionVariables.get(\"_docs\") || \"[]\");",
					"pm.collectionVariables.set(\"_doc\", docs.shift()); pm.collectionVariables.set(\"_docs\", JSON.stringify(docs));"},
				Body: `{"approve": true, "note": "checked against the originals"}`,
				Test: ok(200, "if (JSON.parse(pm.collectionVariables.get(\"_docs\")).length) postman.setNextRequest(pm.info.requestId);")},
		}},
		{"03 Driver goes online", "Training and terms make the driver ACTIVE; liveness confirms the device; the phone (make driver-phone) holds the stream and reports the position.", []req{
			{Name: "Driver: the lesson", Method: "GET", URL: "{{driver}}/training?lang=en", App: "driver",
				Test: ok(200, save("_answers", "JSON.stringify({ version: j.version, answers: j.questions.map(q => ({ question_id: q.id, option_id: q.right_option_id })) })"))},
			{Name: "Driver: the answers", Method: "POST", URL: "{{driver}}/training", App: "driver", Body: "{{_answers}}", Test: ok(200)},
			{Name: "Driver: the terms", Method: "GET", URL: "{{driver}}/terms?lang=en", App: "driver", Test: ok(200, save("terms_version", "j.version"))},
			{Name: "Driver: accept the terms", Method: "POST", URL: "{{driver}}/terms", App: "driver", Body: `{"version": "{{terms_version}}"}`,
				Test: ok(200, check("ACTIVE", "j.status === \"ACTIVE\""))},
			{Name: "Driver: online refused before liveness", Method: "POST", URL: "{{driver}}/online", App: "driver",
				Body: `{"vehicle_id": "{{vehicle_id}}"}`, Test: problem(403, "https://errors.identity.rh/DEVICE_NOT_CONFIRMED")},
			{Name: "Driver: start liveness", Method: "POST", URL: "{{driver}}/liveness", App: "driver", Body: `{"purpose": "NEW_DEVICE"}`,
				Test: ok(201, save("liveness_id", "j.session_id"))},
			{Name: "Driver: liveness passes (stand-in vendor)", Method: "POST", URL: "{{driver}}/liveness/{{liveness_id}}/complete", App: "driver",
				Test: ok(200, check("PASSED", "j.result === \"PASSED\""))},
			{Name: "Driver: refresh (the token now says the device is confirmed)", Method: "POST", URL: "{{driver}}/auth/refresh", App: "driver",
				Body: `{"refresh_token": "{{driver_refresh}}", "device_id": "{{driver_device}}", "attestation": "{{attestation}}"}`,
				Test: ok(200, save("driver_token", "j.access_token"), save("driver_refresh", "j.refresh_token"))},
			{Name: "Driver: go online", Method: "POST", URL: "{{driver}}/online", App: "driver", Body: `{"vehicle_id": "{{vehicle_id}}"}`,
				Test: ok(200, check("ONLINE", "j.status === \"ONLINE\""))},
			{Name: "Phone: hold the stream and report from the pickup", Method: "POST", URL: "{{phone}}/session",
				Desc: "Needs `make driver-phone` running: it becomes this driver's phone.",
				Body: `{"token": "{{driver_token}}", "lat": {{pickup_lat}}, "lng": {{pickup_lng}}}`, Test: ok(200)},
			{Name: "Driver: service types held", Method: "GET", URL: "{{driver}}/service-types", App: "driver",
				Test: ok(200, check("a Myvi holds Just Go only", "j.types[0].held && !j.types[1].held"))},
		}},
		{"04 Rider signs up, adds a card and books", "A new rider sees the car nearby, adds a card on the provider's hosted page, gets a quote over real roads and books.", []req{
			{Name: "Rider: start OTP", Method: "POST", URL: "{{rider}}/auth/otp", App: "rider",
				Pre:  []string{save("rider_phone", "\"+60137\" + "+digits(6)), save("rider_device", "\"rdr-\" + pm.variables.replaceIn(\"{{$guid}}\").slice(0, 8)")},
				Body: `{"phone": "{{rider_phone}}", "device_id": "{{rider_device}}", "attestation": "{{attestation}}"}`,
				Test: ok(200, save("rider_challenge", "j.challenge_id"))},
			{Name: "Rider: verify OTP", Method: "POST", URL: "{{rider}}/auth/verify", App: "rider",
				Body: `{"challenge_id": "{{rider_challenge}}", "code": "{{otp}}", "device_id": "{{rider_device}}", "device": {"platform": "android", "model": "Pixel 8"}}`,
				Test: ok(200, save("rider_token", "j.access_token"), save("rider_id", "j.user_id"))},
			{Name: "Rider: service types in the city", Method: "GET", URL: "{{rider}}/service-types?lat={{pickup_lat}}&lng={{pickup_lng}}&lang=ms", App: "rider",
				Test: ok(200, check("KUL, three types", "j.city === \"KUL\" && j.types.length === 3"))},
			{Name: "Rider: where to?", Method: "POST", URL: "{{rider}}/places/search", App: "rider",
				Desc: "Needs the index from `make maps-search`; without it the answer has search_unavailable.",
				Body: `{"text": "kl sent", "near": {"lat": {{pickup_lat}}, "lng": {{pickup_lng}}}, "lang": "en"}`,
				Test: ok(200, check("KL Sentral, or no index", "j.search_unavailable || j.places[0].name.includes(\"Sentral\")"))},
			{Name: "Rider: the car is nearby", Method: "GET", URL: "{{rider}}/nearby-vehicles?cell={{pickup_cell}}&tier={{tier}}", App: "rider",
				Test: poll("a car in the pickup's cell", "j.vehicles.length > 0")},
			{Name: "Rider: start adding a card", Method: "POST", URL: "{{rider}}/payment-methods/setup", App: "rider",
				Test: ok(201, save("card_session", "j.session_id"), save("card_page", "j.redirect_url"))},
			{Name: "Card page: enter a test card (the provider's hosted page)", Method: "POST", URL: "{{card_page}}",
				Desc: "The stand-in PSP's form, as the app's web view would post it. Test cards only.",
				Form: [][2]string{{"number", "{{card_good}}"}, {"expiry", "12/30"}, {"cvc", "123"}}, Test: []string{status(200)}},
			{Name: "Rider: confirm the card", Method: "POST", URL: "{{rider}}/payment-methods/confirm", App: "rider",
				Body: `{"session_id": "{{card_session}}"}`, Test: ok(201, save("card_id", "j.method_id"))},
			{Name: "Rider: payment methods", Method: "GET", URL: "{{rider}}/payment-methods", App: "rider",
				Test: ok(200, check("the card is the default", "j.methods.some(m => m.method_id === pm.collectionVariables.get(\"card_id\") && m.is_default)"))},
			{Name: "Rider: quote", Method: "POST", URL: "{{rider}}/quotes", App: "rider",
				Body: `{"tiers": ["{{tier}}"], "pickup": {"lat": {{pickup_lat}}, "lng": {{pickup_lng}}}, "dropoff": {"lat": {{dropoff_lat}}, "lng": {{dropoff_lng}}}}`,
				Test: ok(200, check("a quote with supply", "j.offers.length > 0 && !j.offers[0].no_supply"), check("the road to draw", "!!j.route_polyline"),
					save("quote_id", "j.offers[0].quote_id"), save("signed_quote", "j.offers[0].signed_quote"))},
			{Name: "Rider: book", Method: "POST", URL: "{{rider}}/trips", App: "rider",
				Body: `{"quote_id": "{{quote_id}}", "signed_quote": "{{signed_quote}}", "payment_method_id": "{{card_id}}"}`,
				Test: ok(201, save("trip_id", "j.trip_id"))},
			{Name: "Rider: share the trip", Method: "POST", URL: "{{rider}}/trips/{{trip_id}}/share-link", App: "rider",
				Test: ok(200, save("share_token", "j.token"))},
		}},
		{"05 Driver takes and drives the trip", "The offer arrives on the phone's stream; the driver accepts in the booking's trace, arrives, starts, drives the road route and completes; trip map-matches the trace and pricing finalises the fare.", []req{
			{Name: "Phone: the offer arrives", Method: "GET", URL: "{{phone}}/offer?trip_id={{trip_id}}&wait_ms=60000",
				Desc: "Waits up to a minute for dispatch's offer on the stream (driver-bff's GET /offers/active answers too).",
				Test: ok(200, save("offer_id", "j.offer_id"), save("offer_traceparent", "j.traceparent"))},
			{Name: "Driver: accept the offer", Method: "POST", URL: "{{driver}}/offers/{{offer_id}}/accept", App: "driver",
				Header: [][2]string{{"traceparent", "{{offer_traceparent}}"}},
				Desc:   "With the offer's traceparent, so the booking is one trace in Grafana (Tempo).",
				Test:   ok(200, check("this trip", "j.trip_id === pm.collectionVariables.get(\"trip_id\")"))},
			{Name: "Rider: the driver is assigned", Method: "GET", URL: "{{rider}}/trips/active", App: "rider",
				Test: ok(200, check("DRIVER_ASSIGNED with the car's picture", "j.trip.state === \"DRIVER_ASSIGNED\" && j.trip.driver.picture_key === \"perodua-myvi\""))},
			{Name: "Public: the share page", Method: "GET", URL: "{{rider}}/s/{{share_token}}",
				Desc: "No token: what a browser opening the link sees (driver and car, nothing of the rider).",
				Test: ok(200, check("the driver and plate", "!!j.driver_first_name && !!j.plate"))},
			{Name: "Driver: arrived", Method: "POST", URL: "{{driver}}/trips/{{trip_id}}/arrived", App: "driver", Test: []string{status(204)}},
			{Name: "Driver: start the ride", Method: "POST", URL: "{{driver}}/trips/{{trip_id}}/start", App: "driver", Body: `{}`, Test: []string{status(204)}},
			{Name: "Rider: the road ahead", Method: "GET", URL: "{{rider}}/trips/{{trip_id}}/route", App: "rider",
				Desc: "The line on the map and the arrival time; the driver's app asks the same. Traffic stays empty until there are live speeds.",
				Test: ok(200, check("to the drop-off", "j.route.leg === \"TO_DROPOFF\" && j.route.distance_m > 0"))},
			{Name: "Driver: navigate", Method: "POST", URL: "{{driver}}/trips/{{trip_id}}/navigation", App: "driver",
				Desc: "The road from the phone's own position. Its turns stay empty until turns_enabled is on in the maps parameters (maps TSD §5.8).",
				Body: `{"position": {"lat": {{pickup_lat}}, "lng": {{pickup_lng}}}, "accuracy_m": 6}`,
				Test: ok(200, check("to the drop-off", "j.route.leg === \"TO_DROPOFF\" && Array.isArray(j.turns)"))},
			{Name: "Phone: drive to the drop-off by road", Method: "POST", URL: "{{phone}}/drive",
				Desc: "20 m a report, each acked by the gateway: answers once there, with the last acked report's seq.",
				Body: `{"lat": {{dropoff_lat}}, "lng": {{dropoff_lng}}, "road": true}`, Test: ok(200, save("final_seq", "j.final_seq"))},
			{Name: "Driver: complete", Method: "POST", URL: "{{driver}}/trips/{{trip_id}}/complete", App: "driver",
				Body: `{"final_seq": {{final_seq}}, "final_point": {"lat": {{dropoff_lat}}, "lng": {{dropoff_lng}}}}`,
				Test: ok(200, check("the fare is final", "!j.pending && j.fare_minor > 0"), save("fare", "j.fare_minor"))},
			{Name: "Rider: the trip is completed", Method: "GET", URL: "{{rider}}/trips/{{trip_id}}", App: "rider",
				Test: ok(200, check("COMPLETED at the driver's fare", "j.state === \"COMPLETED\" && j.final_fare_minor == pm.collectionVariables.get(\"fare\")"))},
		}},
		{"06 Payment and earnings", "Payments captures the held card (Temporal), the ledger posts the journals, and the driver's earnings and balance show it.", []req{
			{Name: "Rider: the trip is paid", Method: "GET", URL: "{{rider}}/trips/{{trip_id}}/payment", App: "rider",
				Test: poll("PAID", "j.status === \"PAID\"", save("charge_id", "j.charges[0].charge_id"))},
			{Name: "Driver: today's earnings", Method: "GET", URL: "{{driver}}/earnings?from={{today}}&to={{today}}", App: "driver",
				Pre: dates, Test: poll("one trip earned", "j.trips >= 1")},
			{Name: "Driver: balance", Method: "GET", URL: "{{driver}}/balance", App: "driver", Test: ok(200, check("payable", "j.payable_minor > 0"))},
			{Name: "Rider: receipt", Method: "GET", URL: "{{rider}}/trips/{{trip_id}}/receipt", App: "rider",
				Test: ok(200, check("lines add up", "j.lines.reduce((s, l) => s + l.amount_minor, 0) === j.total_minor"))},
		}},
		{"07 Refunds and vouchers", "A refund request waits for an agent; a CS agent approves part of it back to the card. Then admins allow vouchers (four-eyes), an agent refunds the rest as a voucher, and the next quote uses it.", []req{
			{Name: "Rider: refund reasons", Method: "GET", URL: "{{rider}}/refund-reasons", App: "rider", Test: ok(200)},
			{Name: "Rider: ask for a refund", Method: "POST", URL: "{{rider}}/trips/{{trip_id}}/refund-requests", App: "rider",
				Body: `{"reason": "ROUTE_DETOUR"}`, Test: ok(200, check("in review", "j.state === \"IN_REVIEW\""), save("refund_id", "j.refund_id"))},
			{Name: "CS agent: refund queue", Method: "GET", URL: "{{ops}}/refunds/queue", Staff: "cs1",
				Test: ok(200, check("queued", "j.refunds.some(f => f.refund_id === pm.collectionVariables.get(\"refund_id\"))"))},
			{Name: "CS agent: approve RM 5 back to the card", Method: "POST", URL: "{{ops}}/refunds/{{refund_id}}/review", Staff: "cs1",
				Body: `{"decision": "APPROVE", "amount_minor": 500}`, Test: ok(200, check("APPROVED", "j.state === \"APPROVED\""))},
			{Name: "Rider: the refund is paid", Method: "GET", URL: "{{rider}}/refunds/{{refund_id}}", App: "rider", Test: poll("PAID", "j.state === \"PAID\"")},
			{Name: "Admin: propose that card refunds may be vouchers", Method: "POST", URL: "{{ops}}/params/payments/payments/proposals", Staff: "admin",
				Body: `{"patch": {"Refunds": {"Destinations": {"Default": {"CARD": ["ORIGINAL_METHOD", "VOUCHER"]}}}}, "note": "Postman: card refunds may be vouchers"}`,
				Test: ok(200, save("param_version", "j.set.version"))},
			{Name: "Second admin: approve it (four-eyes)", Method: "POST", URL: "{{ops}}/params/payments/payments/versions/{{param_version}}/approve", Staff: "admin2",
				Body: `{"note": "Postman: second pair of eyes"}`, Test: ok(200, check("ACTIVE", "j.set.state === \"ACTIVE\""))},
			{Name: "CS agent: refund the rest", Method: "POST", URL: "{{ops}}/trips/{{trip_id}}/refunds", Staff: "cs1",
				Body: `{"reason": "PRICING_ERROR"}`, Test: ok(200, save("voucher_refund_id", "j.refund_id"), save("voucher_amount", "j.amount_minor"))},
			{Name: "Another agent: approve it as a voucher", Method: "POST", URL: "{{ops}}/refunds/{{voucher_refund_id}}/review", Staff: "cs2",
				Body: `{"decision": "APPROVE", "destination": "VOUCHER", "liable_party": "GOODWILL"}`, Test: ok(200, check("PAID as a voucher", "j.state === \"PAID\" && j.destination === \"VOUCHER\""))},
			{Name: "Rider: the voucher", Method: "GET", URL: "{{rider}}/me/vouchers", App: "rider",
				Test: poll("ISSUED", "j.vouchers.some(v => v.state === \"ISSUED\")")},
			{Name: "Rider: the next quote uses it", Method: "POST", URL: "{{rider}}/quotes", App: "rider",
				Body: `{"tiers": ["{{tier}}"], "pickup": {"lat": {{pickup_lat}}, "lng": {{pickup_lng}}}, "dropoff": {"lat": {{dropoff_lat}}, "lng": {{dropoff_lng}}}}`,
				Test: ok(200, check("voucher applied", "j.offers[0].voucher_minor > 0"))},
		}},
		{"08 Unpaid balance and checkout", "A second ride on a card that declines every capture ends UNPAID: the rider is blocked from booking until they pay on the hosted FPX/DuitNow page.", []req{
			{Name: "Rider: start adding a second card", Method: "POST", URL: "{{rider}}/payment-methods/setup", App: "rider",
				Test: ok(201, save("card_session", "j.session_id"), save("card_page", "j.redirect_url"))},
			{Name: "Card page: a card that declines captures", Method: "POST", URL: "{{card_page}}",
				Form: [][2]string{{"number", "{{card_declines}}"}, {"expiry", "12/30"}, {"cvc", "123"}}, Test: []string{status(200)}},
			{Name: "Rider: confirm it", Method: "POST", URL: "{{rider}}/payment-methods/confirm", App: "rider",
				Body: `{"session_id": "{{card_session}}"}`, Test: ok(201, save("broke_card_id", "j.method_id"))},
			{Name: "Rider: quote from the drop-off", Method: "POST", URL: "{{rider}}/quotes", App: "rider",
				Body: `{"tiers": ["{{tier}}"], "pickup": {"lat": {{dropoff_lat}}, "lng": {{dropoff_lng}}}, "dropoff": {"lat": {{dropoff2_lat}}, "lng": {{dropoff2_lng}}}}`,
				Test: ok(200, save("quote_id", "j.offers[0].quote_id"), save("signed_quote", "j.offers[0].signed_quote"))},
			{Name: "Rider: book on that card", Method: "POST", URL: "{{rider}}/trips", App: "rider",
				Body: `{"quote_id": "{{quote_id}}", "signed_quote": "{{signed_quote}}", "payment_method_id": "{{broke_card_id}}"}`,
				Test: ok(201, save("trip2_id", "j.trip_id"))},
			{Name: "Phone: the offer arrives", Method: "GET", URL: "{{phone}}/offer?trip_id={{trip2_id}}&wait_ms=60000",
				Test: ok(200, save("offer_id", "j.offer_id"), save("offer_traceparent", "j.traceparent"))},
			{Name: "Driver: accept", Method: "POST", URL: "{{driver}}/offers/{{offer_id}}/accept", App: "driver",
				Header: [][2]string{{"traceparent", "{{offer_traceparent}}"}}, Test: ok(200)},
			{Name: "Driver: arrived", Method: "POST", URL: "{{driver}}/trips/{{trip2_id}}/arrived", App: "driver", Test: []string{status(204)}},
			{Name: "Driver: start", Method: "POST", URL: "{{driver}}/trips/{{trip2_id}}/start", App: "driver", Body: `{}`, Test: []string{status(204)}},
			{Name: "Phone: drive there", Method: "POST", URL: "{{phone}}/drive",
				Body: `{"lat": {{dropoff2_lat}}, "lng": {{dropoff2_lng}}, "road": false}`, Test: ok(200, save("final_seq", "j.final_seq"))},
			{Name: "Driver: complete", Method: "POST", URL: "{{driver}}/trips/{{trip2_id}}/complete", App: "driver",
				Body: `{"final_seq": {{final_seq}}, "final_point": {"lat": {{dropoff2_lat}}, "lng": {{dropoff2_lng}}}}`,
				Test: ok(200, save("fare2", "j.fare_minor"))},
			{Name: "Rider: the payment ends UNPAID", Method: "GET", URL: "{{rider}}/trips/{{trip2_id}}/payment", App: "rider",
				Test: poll("UNPAID after the capture retries", "j.status === \"UNPAID\"")},
			{Name: "Rider: what is owed", Method: "GET", URL: "{{rider}}/outstanding", App: "rider",
				Test: ok(200, check("blocked for the fare", "j.blocked && j.blocking_minor == pm.collectionVariables.get(\"fare2\")"))},
			{Name: "Rider: a fresh quote", Method: "POST", URL: "{{rider}}/quotes", App: "rider",
				Body: `{"tiers": ["{{tier}}"], "pickup": {"lat": {{dropoff2_lat}}, "lng": {{dropoff2_lng}}}, "dropoff": {"lat": {{pickup_lat}}, "lng": {{pickup_lng}}}}`,
				Test: ok(200, save("quote_id", "j.offers[0].quote_id"), save("signed_quote", "j.offers[0].signed_quote"))},
			{Name: "Rider: booking is refused while owing", Method: "POST", URL: "{{rider}}/trips", App: "rider",
				Body: `{"quote_id": "{{quote_id}}", "signed_quote": "{{signed_quote}}", "payment_method_id": "{{card_id}}"}`,
				Test: problem(409, "https://errors.trip.rh/UNPAID_BALANCE")},
			{Name: "Rider: pay by FPX", Method: "POST", URL: "{{rider}}/outstanding/checkout", App: "rider", Body: `{"method": "FPX"}`,
				Test: ok(201, check("OPEN", "j.state === \"OPEN\""), save("checkout_id", "j.checkout_id"), save("checkout_page", "j.url"))},
			{Name: "Checkout page: at a bank that declines", Method: "POST", URL: "{{checkout_page}}",
				Form: [][2]string{{"bank", "TESTFAIL"}, {"action", "pay"}}, Test: []string{status(200)}},
			{Name: "Rider: the checkout failed", Method: "GET", URL: "{{rider}}/checkouts/{{checkout_id}}", App: "rider",
				Test: ok(200, check("FAILED", "j.state === \"FAILED\""))},
			{Name: "Rider: pay by DuitNow", Method: "POST", URL: "{{rider}}/outstanding/checkout", App: "rider", Body: `{"method": "DUITNOW"}`,
				Test: ok(201, save("checkout_id", "j.checkout_id"), save("checkout_page", "j.url"))},
			{Name: "Checkout page: pay", Method: "POST", URL: "{{checkout_page}}", Form: [][2]string{{"bank", ""}, {"action", "pay"}}, Test: []string{status(200)}},
			{Name: "Rider: the checkout is paid", Method: "GET", URL: "{{rider}}/checkouts/{{checkout_id}}", App: "rider",
				Test: ok(200, check("PAID the fare", "j.state === \"PAID\" && j.amount_minor == pm.collectionVariables.get(\"fare2\")"))},
			{Name: "Rider: nothing owed", Method: "GET", URL: "{{rider}}/outstanding", App: "rider", Test: poll("unblocked", "!j.blocked")},
		}},
		{"09 Driver's money", "The driver steps up with an OTP and adds a payout account in their own name (the bank's name check), then reads payouts, the week's statement, and what they owe.", []req{
			{Name: "Bank sandbox: an account in the driver's name", Method: "POST", URL: "{{psp}}/sandbox/payees",
				Pre:  []string{save("driver_account", "\"8\" + "+digits(8)+" + \"1\"")},
				Body: `{"bank_code": "MBB", "account_number": "{{driver_account}}", "holder_name": "AMINAH BINTI ALI"}`, Test: []string{status(200)}},
			{Name: "Driver: no account yet", Method: "GET", URL: "{{driver}}/bank-account", App: "driver", Test: ok(200, check("none", "!j.has_account"))},
			{Name: "Driver: step-up OTP", Method: "POST", URL: "{{driver}}/step-up", App: "driver", Body: `{"purpose": "BANK_ACCOUNT"}`,
				Test: ok(200, save("stepup_challenge", "j.challenge_id"))},
			{Name: "Driver: verify the step-up", Method: "POST", URL: "{{driver}}/step-up/verify", App: "driver",
				Body: `{"challenge_id": "{{stepup_challenge}}", "code": "{{otp}}"}`, Test: ok(200, save("driver_stepup", "j.access_token"))},
			{Name: "Driver: add the payout account (step-up token)", Method: "PUT", URL: "{{driver}}/bank-account", App: "driver",
				Header: [][2]string{{"Authorization", "Bearer {{driver_stepup}}"}},
				Body:   `{"bank_code": "MBB", "account_number": "{{driver_account}}"}`, Test: ok(200, check("saved", "j.has_account"))},
			{Name: "Driver: payouts", Method: "GET", URL: "{{driver}}/payouts", App: "driver", Test: ok(200)},
			{Name: "Driver: this week's statement", Method: "GET", URL: "{{driver}}/statements?period=WEEK&start={{monday}}", App: "driver", Pre: dates, Test: ok(200)},
			{Name: "Driver: nothing due, so no FPX checkout", Method: "POST", URL: "{{driver}}/debt/checkout", App: "driver", Body: `{"method": "FPX"}`,
				Test: problem(409, "https://errors.payments.rh/NOTHING_DUE")},
		}},
		{"10 Finance: books, reconciliation, payouts, chargebacks", "Finance reads the ledger, the stand-in PSP settles the card payment and the bank pays it in, reconciliation matches all three, an unannounced transfer is cleared from suspense four-eyes; a payout hold takes two to release; a disputed payment is contested with its evidence and won.", []req{
			{Name: "Finance: trial balance", Method: "GET", URL: "{{ops}}/ledger/trial-balance?date={{today}}", Staff: "finance", Pre: dates,
				Test: ok(200, check("balanced", "j.debit_total_minor === j.credit_total_minor"))},
			{Name: "Finance: the trip's journal", Method: "GET", URL: "{{ops}}/ledger/journal?ref=trip:{{trip_id}}:completion", Staff: "finance", Test: ok(200)},
			{Name: "Finance: the capture's payment instruction", Method: "GET", URL: "{{ops}}/recon/instructions?source_id={{charge_id}}", Staff: "finance",
				Test: ok(200, check("one CAPTURE", "j.instructions.length === 1 && j.instructions[0].kind === \"CAPTURE\""),
					save("provider_ref", "j.instructions[0].provider_ref"))},
			{Name: "PSP sandbox: cut a settlement batch", Method: "POST", URL: "{{psp}}/sandbox/settlements", Body: `{}`,
				Test: ok(200, save("batch_id", "j.batch_id"))},
			{Name: "Bank sandbox: a transfer nobody announced", Method: "POST", URL: "{{psp}}/sandbox/bank/credits",
				Pre:  []string{save("stray", "1000 + Math.floor(Math.random() * 9000)")},
				Body: `{"amount_minor": {{stray}}, "reference": "Postman transfer"}`, Test: ok(200, save("bank_ref", "j.bank_ref"))},
			{Name: "Finance: run reconciliation", Method: "POST", URL: "{{ops}}/recon/run", Staff: "finance",
				Test: ok(200, check("imported the batch and bank lines", "j.batches_imported >= 1 && j.bank_lines_imported >= 2"))},
			{Name: "Finance: the capture is settled", Method: "GET", URL: "{{ops}}/recon/instructions?source_id={{charge_id}}", Staff: "finance",
				Test: ok(200, check("SETTLED in the batch", "j.instructions[0].state === \"SETTLED\""))},
			{Name: "Finance: settlement batches", Method: "GET", URL: "{{ops}}/recon/batches?limit=20", Staff: "finance", Test: ok(200)},
			{Name: "Finance: the transfer is a break in suspense", Method: "GET", URL: "{{ops}}/recon/breaks?limit=200", Staff: "finance",
				Test: ok(200, "const b = j.breaks.find(x => x.subject === \"operating:\" + pm.collectionVariables.get(\"bank_ref\"));",
					check("UNEXPLAINED_BANK_LINE in suspense", "!!b && b.kind === \"UNEXPLAINED_BANK_LINE\" && b.suspense"), "if (b) "+save("break_id", "b.break_id"))},
			{Name: "Finance: move it to the driver's commission debt", Method: "POST", URL: "{{ops}}/ledger/adjustments", Staff: "finance",
				Body: `{"kind": "MANUAL", "reason_code": "CORRECTION", "note": "Postman: the driver paid their commission debt by bank transfer",
 "lines": [{"account_code": "suspense", "direction": "D", "amount_minor": {{stray}}},
           {"account_code": "driver_commission_receivable:{{driver_id}}", "direction": "C", "amount_minor": {{stray}}}]}`,
				Test: ok(200, save("adjustment_id", "j.adjustment_id"))},
			{Name: "Second Finance user: approve the journal", Method: "POST", URL: "{{ops}}/ledger/adjustments/{{adjustment_id}}/approve", Staff: "finance2",
				Body: `{}`, Test: ok(200, save("journal_ref", "j.external_ref"))},
			{Name: "Finance: resolve the break with it", Method: "POST", URL: "{{ops}}/recon/breaks/{{break_id}}/resolve", Staff: "finance",
				Body: `{"resolution": "ADJUSTED", "journal_ref": "{{journal_ref}}", "note": "Postman: moved to the driver's commission debt"}`,
				Test: ok(200, check("RESOLVED", "j.state === \"RESOLVED\""))},
			{Name: "Finance: statements (balance sheet, P&L)", Method: "GET", URL: "{{ops}}/ledger/statements?from={{today}}&to={{today}}", Staff: "finance", Test: ok(200)},
			{Name: "Finance: operating account history", Method: "GET", URL: "{{ops}}/ledger/account-history?account=bank:operating&from={{today}}&to={{today}}&page_size=50", Staff: "finance", Test: ok(200)},
			{Name: "Safety lead: hold the driver's payouts", Method: "POST", URL: "{{ops}}/payouts/holds", Staff: "safetylead",
				Body: `{"driver_id": "{{driver_id}}", "reason": "FRAUD_REVIEW", "note": "checking a fraud ring report"}`, Test: ok(200, save("payout_hold_id", "j.hold_id"))},
			{Name: "Finance: ask to release it", Method: "POST", URL: "{{ops}}/payouts/holds/{{payout_hold_id}}/release", Staff: "finance",
				Body: `{"note": "no fraud found here"}`, Test: ok(200)},
			{Name: "Second Finance user: approve the release", Method: "POST", URL: "{{ops}}/payouts/holds/{{payout_hold_id}}/approve-release", Staff: "finance2",
				Test: ok(200, check("RELEASED", "j.state === \"RELEASED\""))},
			{Name: "Card scheme sandbox: the rider disputes the payment", Method: "POST", URL: "{{psp}}/sandbox/disputes",
				Body: `{"payment_ref": "{{provider_ref}}", "reason": "FRAUD", "outcome": "WIN"}`, Test: ok(200, save("dispute_case", "j.case_id"))},
			{Name: "Finance: the chargeback is open", Method: "GET", URL: "{{ops}}/chargebacks?state=OPEN", Staff: "finance",
				Test: poll("the case reached Finance", "j.chargebacks.some(c => c.case_id === pm.collectionVariables.get(\"dispute_case\"))",
					save("chargeback_id", "j.chargebacks.find(c => c.case_id === pm.collectionVariables.get(\"dispute_case\")).chargeback_id"))},
			{Name: "Finance: the chargeback and its evidence pack", Method: "GET", URL: "{{ops}}/chargebacks/{{chargeback_id}}", Staff: "finance",
				Test: ok(200, check("evidence without locations", "!!j.evidence.trip && !/pickup|dropoff|polyline|\"lat/.test(pm.response.text())"))},
			{Name: "Finance: contest it now", Method: "POST", URL: "{{ops}}/chargebacks/{{chargeback_id}}/submit", Staff: "finance",
				Test: ok(200, check("SUBMITTED", "j.state === \"SUBMITTED\""))},
			{Name: "Card scheme sandbox: decide the case", Method: "POST", URL: "{{psp}}/sandbox/disputes/{{dispute_case}}/decide", Body: `{}`, Test: []string{status(200)}},
			{Name: "Finance: won", Method: "GET", URL: "{{ops}}/chargebacks/{{chargeback_id}}", Staff: "finance", Test: poll("WON", "j.state === \"WON\"")},
		}},
		{"11 Ops: parameters and enforcement", "City ops may read but not change parameters; one admin proposes a dispatch change and a second approves it (four-eyes). A safety agent suspends the driver with a case and reactivates them; the driver appeals a second suspension and the safety lead upholds it.", []req{
			{Name: "City ops: dispatch parameters", Method: "GET", URL: "{{ops}}/params/dispatch", Staff: "cityops", Test: ok(200)},
			{Name: "City ops: may not propose", Method: "POST", URL: "{{ops}}/params/dispatch/dispatch/proposals", Staff: "cityops",
				Body: `{"patch": {"RetryEmpty": "6s"}, "note": "Postman: retry empty searches later"}`, Test: problem(403, "https://errors.ops-bff.rh/ROLE_REQUIRED")},
			{Name: "Admin: propose", Method: "POST", URL: "{{ops}}/params/dispatch/dispatch/proposals", Staff: "admin",
				Body: `{"patch": {"RetryEmpty": "6s"}, "note": "Postman: retry empty searches later"}`,
				Test: ok(200, check("PENDING_APPROVAL", "j.set.state === \"PENDING_APPROVAL\""), save("param_version", "j.set.version"))},
			{Name: "Admin: cannot approve their own", Method: "POST", URL: "{{ops}}/params/dispatch/dispatch/versions/{{param_version}}/approve", Staff: "admin",
				Body: `{"note": "approving my own"}`, Test: problem(403, "https://errors.dispatch.rh/PARAMS_FOUR_EYES_REQUIRED")},
			{Name: "Second admin: approve", Method: "POST", URL: "{{ops}}/params/dispatch/dispatch/versions/{{param_version}}/approve", Staff: "admin2",
				Body: `{"note": "Postman: second pair of eyes"}`, Test: ok(200, check("ACTIVE", "j.set.state === \"ACTIVE\""))},
			{Name: "Safety agent: suspend the driver", Method: "POST", URL: "{{ops}}/drivers/{{driver_id}}/suspend", Staff: "safety",
				Pre:  []string{save("enforce_case", "pm.variables.replaceIn(\"{{$guid}}\")")},
				Body: `{"reason_code": "SAFETY_REPORT", "evidence_category": "RIDER_REPORT", "note": "rider safety report", "case_id": "{{enforce_case}}"}`,
				Test: ok(200, check("SUSPENDED", "j.driver_status === \"SUSPENDED\""))},
			{Name: "Safety agent: the driver's actions", Method: "GET", URL: "{{ops}}/drivers/{{driver_id}}", Staff: "safety",
				Test: ok(200, save("action_id", "j.actions.find(a => a.case_id === pm.collectionVariables.get(\"enforce_case\")).action_id"))},
			{Name: "Safety agent: reactivate", Method: "POST", URL: "{{ops}}/drivers/{{driver_id}}/reactivate", Staff: "safety",
				Body: `{"action_id": "{{action_id}}", "reason_code": "CLEARED", "note": "report not substantiated"}`, Test: ok(200)},
			{Name: "Safety agent: suspend again, without a case", Method: "POST", URL: "{{ops}}/drivers/{{driver_id}}/suspend", Staff: "safety",
				Body: `{"reason_code": "CANCELLATIONS", "evidence_category": "TRIP_RECORDS", "note": "too many cancelled trips"}`,
				Test: ok(200, save("action_id", "j.action_id"))},
			{Name: "Driver: ask for a review", Method: "POST", URL: "{{driver}}/appeals", App: "driver",
				Body: `{"action_id": "{{action_id}}", "text": "The riders did not come."}`,
				Test: ok(201, check("the appeal is open", "j.open_actions[0].appeal.state === \"OPEN\""))},
			{Name: "Safety lead: open appeals", Method: "GET", URL: "{{ops}}/appeals?limit=200", Staff: "safetylead",
				Test: ok(200, save("appeal_id", "j.appeals.find(a => a.action_id === pm.collectionVariables.get(\"action_id\")).appeal_id"))},
			{Name: "Safety lead: uphold the appeal", Method: "POST", URL: "{{ops}}/appeals/{{appeal_id}}/decide", Staff: "safetylead",
				Body: `{"uphold": true, "note": "the riders did not come"}`, Test: ok(200, check("ACTIVE", "j.driver_status === \"ACTIVE\""))},
		}},
		{"12 Trust and safety", "SOS holds the driver until the safety lead clears it; the case keeps its evidence and a legal hold; reports, a lost item and a block reach the safety team and dispatch; a mock-location app suspends the driver.", []req{
			{Name: "Rider: SOS", Method: "POST", URL: "{{rider}}/trips/{{trip_id}}/sos", App: "rider",
				Body: `{"point": {"lat": {{dropoff_lat}}, "lng": {{dropoff_lng}}}}`, Test: ok(200, save("sos_case", "j.case_id"))},
			{Name: "Driver: held (suspended)", Method: "GET", URL: "{{driver}}/me", App: "driver", Test: poll("SUSPENDED", "j.status === \"SUSPENDED\"")},
			{Name: "Safety agent: P1 case first in the queue", Method: "GET", URL: "{{ops}}/safety/cases", Staff: "safety",
				Test: ok(200, check("P1 first", "j.cases[0].case_id === pm.collectionVariables.get(\"sos_case\") && j.cases[0].priority === 1"))},
			{Name: "Safety agent: acknowledge", Method: "POST", URL: "{{ops}}/safety/cases/{{sos_case}}/ack", Staff: "safety", Test: ok(200)},
			{Name: "Safety agent: cannot resolve a P1", Method: "POST", URL: "{{ops}}/safety/cases/{{sos_case}}/resolve", Staff: "safety",
				Body: `{"resolution_code": "NO_ISSUE"}`, Test: problem(403, "https://errors.trust-safety.rh/SAFETY_LEAD_REQUIRED")},
			{Name: "Safety agent: the case and its hold", Method: "GET", URL: "{{ops}}/safety/cases/{{sos_case}}", Staff: "safety",
				Test: ok(200, check("one SUSPEND_DRIVER flag", "j.flags.length === 1 && j.flags[0].action === \"SUSPEND_DRIVER\""), save("flag_id", "j.flags[0].flag_id"))},
			{Name: "Safety lead: clear the hold", Method: "POST", URL: "{{ops}}/safety/flags/{{flag_id}}/clear", Staff: "safetylead",
				Body: `{"reason": "CALLED_BOTH"}`, Test: ok(200)},
			{Name: "Driver: active again", Method: "GET", URL: "{{driver}}/me", App: "driver", Test: poll("ACTIVE", "j.status === \"ACTIVE\"")},
			{Name: "Safety lead: resolve", Method: "POST", URL: "{{ops}}/safety/cases/{{sos_case}}/resolve", Staff: "safetylead",
				Body: `{"resolution_code": "NO_ISSUE"}`, Test: ok(200, check("RESOLVED", "j.state === \"RESOLVED\""))},
			{Name: "Safety agent: the case's evidence", Method: "GET", URL: "{{ops}}/safety/cases/{{sos_case}}/evidence", Staff: "safety",
				Test: poll("trip and trace copied", "j.items.length >= 2")},
			{Name: "Safety lead: legal hold", Method: "POST", URL: "{{ops}}/safety/cases/{{sos_case}}/holds", Staff: "safetylead",
				Body: `{"reason": "police request", "authority_ref": "IPD-POSTMAN-1"}`, Test: ok(200, save("legal_hold_id", "j.hold_id"))},
			{Name: "Safety lead: holds on the case", Method: "GET", URL: "{{ops}}/safety/holds?case_id={{sos_case}}", Staff: "safetylead", Test: ok(200)},
			{Name: "Safety lead: lift it", Method: "POST", URL: "{{ops}}/safety/holds/{{legal_hold_id}}/lift", Staff: "safetylead",
				Body: `{"reason": "police closed the file"}`, Test: ok(200, check("lifted", "!!j.lifted_at_ms"))},
			{Name: "Rider: report dangerous driving", Method: "POST", URL: "{{rider}}/trips/{{trip_id}}/safety-report", App: "rider",
				Body: `{"category": "DANGEROUS_DRIVING", "text": "Postman: ran a red light"}`, Test: ok(200, save("report_case", "j.case_id"))},
			{Name: "Driver: report the rider", Method: "POST", URL: "{{driver}}/trips/{{trip_id}}/safety-report", App: "driver",
				Body: `{"category": "OTHER", "text": "Postman: the rider was rude"}`, Test: ok(200)},
			{Name: "Rider: lost item", Method: "POST", URL: "{{rider}}/trips/{{trip_id}}/lost-item", App: "rider",
				Body: `{"description": "Postman: black umbrella"}`, Test: ok(200, save("lost_case", "j.case_id"))},
			{Name: "Safety agent: returned", Method: "POST", URL: "{{ops}}/safety/cases/{{lost_case}}/resolve", Staff: "safety",
				Body: `{"resolution_code": "RETURNED"}`, Test: ok(200)},
			{Name: "Rider: block the driver", Method: "POST", URL: "{{rider}}/trips/{{trip_id}}/block-driver", App: "rider", Test: []string{status(204)}},
			{Name: "Driver: online again", Method: "POST", URL: "{{driver}}/online", App: "driver", Body: `{"vehicle_id": "{{vehicle_id}}"}`, Test: ok(200)},
			{Name: "Phone: pings from a mock-location app", Method: "POST", URL: "{{phone}}/mock", Body: `{"on": true}`, Test: ok(200)},
			{Name: "Driver: suspended for mock location", Method: "GET", URL: "{{driver}}/me", App: "driver", Test: poll("SUSPENDED", "j.status === \"SUSPENDED\"")},
			{Name: "Phone: real locations again", Method: "POST", URL: "{{phone}}/mock", Body: `{"on": false}`, Test: ok(200)},
			{Name: "Safety agent: the fraud case", Method: "GET", URL: "{{ops}}/drivers/{{driver_id}}", Staff: "safety",
				Test: ok(200, "const a = j.actions.find(x => x.reason_code === \"MOCK_LOCATION\");", check("suspended for MOCK_LOCATION", "!!a"),
					"if (a) "+save("fraud_case", "a.case_id"))},
			{Name: "Safety agent: its flag", Method: "GET", URL: "{{ops}}/safety/cases/{{fraud_case}}", Staff: "safety",
				Test: ok(200, check("FRAUD", "j.case.kind === \"FRAUD\""), save("flag_id", "j.flags[0].flag_id"))},
			{Name: "Safety lead: false positive", Method: "POST", URL: "{{ops}}/safety/flags/{{flag_id}}/clear", Staff: "safetylead",
				Body: `{"reason": "FALSE_POSITIVE"}`, Test: ok(200)},
			{Name: "Driver: active", Method: "GET", URL: "{{driver}}/me", App: "driver", Test: poll("ACTIVE", "j.status === \"ACTIVE\"")},
			{Name: "Rider: a third card asks for 3-D Secure", Method: "POST", URL: "{{rider}}/payment-methods/setup", App: "rider",
				Desc: "Card testing: the third setup makes the provider's page ask for 3-D Secure; from the sixth, adding a card is refused.",
				Test: ok(201, save("card_session", "j.session_id"), save("card_page", "j.redirect_url"))},
			{Name: "Card page: the card, then the 3-D Secure form", Method: "POST", URL: "{{card_page}}",
				Form: [][2]string{{"number", "{{card_3ds}}"}, {"expiry", "12/30"}, {"cvc", "123"}},
				Test: []string{status(200), check("asks for 3-D Secure", "pm.response.text().includes(\"3-D Secure\")")}},
			{Name: "Card page: the 3-D Secure code", Method: "POST", URL: "{{card_page}}/3ds", Form: [][2]string{{"code", "123456"}}, Test: []string{status(200)}},
			{Name: "Rider: confirm the third card", Method: "POST", URL: "{{rider}}/payment-methods/confirm", App: "rider",
				Body: `{"session_id": "{{card_session}}"}`, Test: ok(201)},
		}},
		{"13 Wrap up", "The driver goes offline and the phone hangs up, so the next run's rider does not meet this driver.", []req{
			{Name: "Driver: go offline", Method: "POST", URL: "{{driver}}/offline", App: "driver", Test: ok(200)},
			{Name: "Phone: hang up", Method: "DELETE", URL: "{{phone}}/session", Test: ok(200)},
		}},
	}
}

// testPhoto stands in for every photo of a paper: the store checks its size and SHA-256 only.
const testPhoto = "a photo of a paper, for testing"

func photoSum(enc func([]byte) string) string {
	sum := sha256.Sum256([]byte(testPhoto))
	return enc(sum[:])
}

// readyChecks asks each service's admin port for /readyz from the test script.
func readyChecks() []string {
	svcs := [][2]string{{"identity", "9201"}, {"driver-supply", "9301"}, {"trip", "9101"}, {"location", "9401"}, {"maps", "9921"},
		{"pricing", "9501"}, {"dispatch", "9601"}, {"device-gateway", "9701"}, {"push-router", "9801"}, {"ledger", "9901"},
		{"payments", "9911"}, {"trust-safety", "9931"}, {"rider-bff", "8101"}, {"driver-bff", "8201"}, {"ops-bff", "8301"}}
	out := []string{"const svcs = {"}
	for _, s := range svcs {
		out = append(out, fmt.Sprintf("  %q: %s,", s[0], s[1]))
	}
	return append(out, "};",
		"Object.entries(svcs).forEach(([name, port]) => pm.sendRequest(\"http://localhost:\" + port + \"/readyz\", (err, res) =>",
		"  pm.test(name + \" ready\", () => pm.expect(!err && res.code === 200, name + \" on :\" + port + \" (make dev-up)\").to.be.true)));",
		"pm.sendRequest(pm.environment.get(\"phone\") + \"/state\", (err) =>",
		"  pm.test(\"driver phone running (make driver-phone)\", () => pm.expect(!err).to.be.true));")
}

// ---------------------------------------------------------------- collection JSON

var collectionPre = []string{
	"// Marks on a request become headers here: X-Go-App (rider or driver) sends the app's version",
	"// headers, device and token; X-Go-Staff (a devidp login) sends that login's session cookie and,",
	"// on writes, its CSRF token. Every app or console write gets a fresh Idempotency-Key.",
	"const h = pm.request.headers;",
	"const write = pm.request.method !== \"GET\";",
	"const app = h.get(\"X-Go-App\");",
	"if (app) {",
	"  h.remove(\"X-Go-App\");",
	"  h.upsert({ key: \"X-Platform\", value: \"android\" });",
	"  h.upsert({ key: \"X-App-Version\", value: pm.environment.get(\"app_version\") });",
	"  const device = pm.collectionVariables.get(app + \"_device\");",
	"  if (device) h.upsert({ key: \"X-Device-Id\", value: device });",
	"  const token = pm.collectionVariables.get(app + \"_token\");",
	"  if (token && !h.has(\"Authorization\")) h.upsert({ key: \"Authorization\", value: \"Bearer \" + token });",
	"}",
	"const login = h.get(\"X-Go-Staff\");",
	"if (login) {",
	"  h.remove(\"X-Go-Staff\");",
	"  const cookie = pm.collectionVariables.get(\"staff_\" + login + \"_cookie\");",
	"  if (!cookie) throw new Error(\"no session for \" + login + \": run the folder 00 Setup first\");",
	"  h.upsert({ key: \"Cookie\", value: cookie });",
	"  if (write) h.upsert({ key: \"X-CSRF-Token\", value: pm.collectionVariables.get(\"staff_\" + login + \"_csrf\") });",
	"}",
	"if (write && (app || login) && !h.has(\"Idempotency-Key\")) h.upsert({ key: \"Idempotency-Key\", value: pm.variables.replaceIn(\"{{$guid}}\") });",
}

var collectionTest = []string{
	"// A failed answer's problem document, in the console (Postman) or Newman's output.",
	"if (pm.response.code >= 400) console.log(pm.info.requestName, pm.response.code, pm.response.text().slice(0, 400));",
}

func script(listen string, lines []string) map[string]any {
	return map[string]any{"listen": listen, "script": map[string]any{"type": "text/javascript", "exec": lines}}
}

func collection(fs []folder) map[string]any {
	var items []any
	for _, f := range fs {
		var reqs []any
		for _, r := range f.Items {
			reqs = append(reqs, item(f.Name, r))
		}
		items = append(items, map[string]any{"name": f.Name, "description": f.Desc, "item": reqs})
	}
	return map[string]any{
		"info": map[string]any{
			"_postman_id": uuid.NewSHA1(ns, []byte("collection")).String(),
			"name":        "Go — local stack, feature by feature",
			"description": "Every feature of the Go platform, step by step, against the local stack: start it with `make up`, `make dev-up` and `make driver-phone`, select the \"Go local\" environment, and run the collection (Runner, or `make postman-run`). Folders run in order; each saves the IDs the next ones use. Generated by tools/postmangen (`make postman`); guide in docs/06-delivery/local-stack.md.",
			"schema":      "https://schema.getpostman.com/json/collection/v2.1.0/collection.json",
		},
		"event":    []any{script("prerequest", collectionPre), script("test", collectionTest)},
		"variable": []any{},
		"item":     items,
	}
}

func item(folderName string, r req) map[string]any {
	var hdr []any
	if r.App != "" {
		hdr = append(hdr, map[string]any{"key": "X-Go-App", "value": r.App, "description": "replaced by the collection's script"})
	}
	if r.Staff != "" {
		hdr = append(hdr, map[string]any{"key": "X-Go-Staff", "value": r.Staff, "description": "replaced by the collection's script"})
	}
	for _, h := range r.Header {
		hdr = append(hdr, map[string]any{"key": h[0], "value": h[1]})
	}
	rq := map[string]any{"method": r.Method, "url": r.URL, "header": hdr}
	if r.Desc != "" {
		rq["description"] = r.Desc
	}
	switch {
	case r.Body != "":
		hdr = append(hdr, map[string]any{"key": "Content-Type", "value": "application/json"})
		rq["header"] = hdr
		rq["body"] = map[string]any{"mode": "raw", "raw": r.Body, "options": map[string]any{"raw": map[string]any{"language": "json"}}}
	case r.Raw != "":
		rq["body"] = map[string]any{"mode": "raw", "raw": r.Raw}
	case r.Form != nil:
		var kv []any
		for _, f := range r.Form {
			kv = append(kv, map[string]any{"key": f[0], "value": f[1]})
		}
		rq["body"] = map[string]any{"mode": "urlencoded", "urlencoded": kv}
	}
	it := map[string]any{"id": uuid.NewSHA1(ns, []byte(folderName+"/"+r.Name)).String(), "name": r.Name, "request": rq}
	var ev []any
	if len(r.Pre) > 0 {
		ev = append(ev, script("prerequest", r.Pre))
	}
	if len(r.Test) > 0 {
		ev = append(ev, script("test", r.Test))
	}
	if ev != nil {
		it["event"] = ev
	}
	// The console's session is sent by hand (several logins share one cookie name), and the
	// sign-in hops are read one redirect at a time.
	ppb := map[string]any{}
	if r.Staff != "" || strings.HasPrefix(r.URL, "{{ops}}") || r.NoRedirect {
		ppb["disableCookies"] = true
	}
	if r.NoRedirect {
		ppb["followRedirects"] = false
	}
	if len(ppb) > 0 {
		it["protocolProfileBehavior"] = ppb
	}
	return it
}

func environment(cell string) map[string]any {
	vals := [][3]string{
		{"rider", "http://localhost:8100/v1", "rider-bff"},
		{"driver", "http://localhost:8200/v1", "driver-bff"},
		{"ops", "http://localhost:8300/v1", "ops-bff (the console's API)"},
		{"psp", "http://localhost:9912", "the stand-in PSP: hosted card and checkout pages, and the sandbox controls of the simulated rails"},
		{"phone", "http://127.0.0.1:9799", "make driver-phone"},
		{"otp", "123456", "the local identity's fixed OTP (IDENTITY_DEV_OTP)"},
		{"attestation", "dev-passed", "the local attestation stand-in"},
		{"app_version", "3.2.0", ""},
		{"tier", "car", "Just Go"},
		{"staff_logins", "reviewer,cs1,cs2,admin,admin2,cityops,finance,finance2,safety,safetylead", "devidp users signed in by 00 Setup"},
		{"pickup_lat", fmt.Sprint(pickupLat), ""}, {"pickup_lng", fmt.Sprint(pickupLng), ""},
		{"pickup_cell", cell, "H3 resolution 8 cell of the pickup"},
		{"dropoff_lat", fmt.Sprint(dropoffLat), ""}, {"dropoff_lng", fmt.Sprint(dropoffLng), ""},
		{"dropoff2_lat", fmt.Sprint(dropoff2Lat), ""}, {"dropoff2_lng", fmt.Sprint(dropoff2Lng), ""},
		{"card_good", "4111111111111111", "test card: authorises and captures"},
		{"card_declines", "4000000000009995", "test card: authorises, declines every capture"},
		{"card_3ds", "5555555555554444", "test card for the 3-D Secure step"},
	}
	var v []any
	for _, x := range vals {
		e := map[string]any{"key": x[0], "value": x[1], "type": "default", "enabled": true}
		if x[2] != "" {
			e["description"] = x[2]
		}
		v = append(v, e)
	}
	return map[string]any{"id": uuid.NewSHA1(ns, []byte("environment")).String(), "name": "Go local", "values": v,
		"_postman_variable_scope": "environment"}
}
