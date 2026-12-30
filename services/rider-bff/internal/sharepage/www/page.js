// The page behind a shared link (SAF-FR-04, trust-safety TSD §5.2). It asks for the trip every
// few seconds while someone looks at it, and loads nothing from any other site. The map comes after the
// words, and the page is complete without it.
'use strict';

const EVERY = 5000; // ms between two answers
const SLOWEST = 60000; // ms, after repeated failures
const OLD = 60000; // ms: an older position is "last seen"

const el = (id) => document.getElementById(id);
const token = location.pathname.split('/').pop();
const clock = new Intl.DateTimeFormat('en-MY', { timeZone: 'Asia/Kuala_Lumpur', hour: 'numeric', minute: '2-digit', hour12: true });

let timer = 0;
let over = false;
let failures = 0;
let positionAt = 0; // the server's clock
let ahead = 0; // the server's clock minus this device's, which may be wrong

function set(id, text) {
  const e = el(id);
  if (e.textContent !== text) e.textContent = text; // the title is read aloud only when it changes
  e.hidden = !text;
}

function ago(ms) {
  const s = Math.max(0, Math.round(ms / 1000));
  return s < 60 ? `${s} s ago` : `${Math.floor(s / 60)} min ago`;
}

function showFresh() {
  if (!positionAt) return set('fresh', failures ? 'No connection. Trying again.' : '');
  const age = Date.now() + ahead - positionAt;
  const seen = age > OLD ? `The car was last seen ${ago(age)}.` : `Updated ${ago(age)}.`;
  set('fresh', failures ? `No connection. ${seen}` : seen);
  if (mark) mark.setOpacity(age > OLD ? '0.5' : '1');
}

const titles = {
  SEARCHING: 'Looking for a driver',
  DRIVER_ASSIGNED: 'The car is coming',
  DRIVER_ARRIVED: 'The car is at the pickup',
  ON_TRIP: 'On the way',
};

function when(trip) {
  if (!trip.arrives_at_ms) return '';
  if (trip.arrives_at_ms <= Date.now() + ahead) return trip.state === 'ON_TRIP' ? 'Arriving now.' : 'At the pickup very soon.';
  const time = clock.format(trip.arrives_at_ms);
  return trip.state === 'ON_TRIP' ? `Arriving about ${time}.` : `At the pickup about ${time}.`;
}

// The map: ours, in the app's look (map.json is the app's MapStyle.kt, exported), with the car on it.
const mapURL = document.querySelector('meta[name=map]').content;
const CARS = ['white', 'silver', 'grey', 'black', 'red', 'blue', 'brown', 'green'];
const GLIDE = 1000; // ms, for the car to reach its next position
const FOLLOW_AGAIN = 15000; // ms after someone last moved the map
let map = null;
let mark = null; // the car on the map
let noMap = !mapURL;
let place = null; // where the car is drawn, [lng, lat]
let picture = '';
let glide = 0;
let touchedAt = -Infinity;

function closeMap() {
  noMap = true;
  cancelAnimationFrame(glide);
  map?.remove();
  map = null;
  mark = null;
  el('map').hidden = true;
}

const json = async (url) => {
  const res = await fetch(url, { credentials: 'omit', referrerPolicy: 'no-referrer' });
  if (!res.ok) throw new Error(`${url} ${res.status}`);
  return res.json();
};

const script = (src) => new Promise((done, failed) => {
  const s = document.createElement('script');
  s.src = src;
  s.onload = done;
  s.onerror = failed;
  document.head.append(s);
});

/** The green sign behind a highway's number; the map stretches it to the text. */
function sign() {
  const c = document.createElement('canvas');
  c.width = 40;
  c.height = 28;
  const g = c.getContext('2d');
  g.fillStyle = '#1b6e3c';
  g.beginPath();
  g.moveTo(6, 0);
  g.arcTo(40, 0, 40, 28, 6);
  g.arcTo(40, 28, 0, 28, 6);
  g.arcTo(0, 28, 0, 0, 6);
  g.arcTo(0, 0, 40, 0, 6);
  g.fill();
  return g.getImageData(0, 0, 40, 28);
}

async function openMap() {
  const giveUp = setTimeout(closeMap, 40000); // no picture by then: the words alone are better than an empty box
  try {
    const [gl, layers, tiles] = await Promise.all([
      import('/s/assets/lib/maplibre-gl-6.23.1.mjs'), json('/s/assets/map.json'), json(`${mapURL}/malaysia.json`),
      script('/s/assets/lib/pmtiles-4.5.0.js'),
    ]);
    if (noMap) return;
    gl.setWorkerUrl('/s/assets/lib/maplibre-gl-worker-6.23.1.mjs');
    gl.addProtocol('pmtiles', new pmtiles.Protocol().tile);
    map = new gl.Map({
      container: 'canvas',
      style: { version: 8, glyphs: `${mapURL}/fonts/{fontstack}/{range}.pbf`, sources: { tiles: { type: 'vector', url: tiles.tiles[0] } }, layers },
      center: place,
      zoom: 15.5,
      dragRotate: false,
      pitchWithRotate: false,
      attributionControl: false, // the credit is on the page, in our own type
    });
    map.touchZoomRotate.disableRotation();
    map.keyboard.disableRotation();
    map.addImage('sign', sign(), { pixelRatio: 2, stretchX: [[8, 32]], stretchY: [[8, 20]] });
    for (const e of ['dragstart', 'zoomstart']) map.on(e, (ev) => { if (ev.originalEvent) touchedAt = performance.now(); });
    map.once('load', () => clearTimeout(giveUp));
    const img = new Image();
    img.id = 'car-mark';
    img.alt = 'The car';
    img.src = picture;
    mark = new gl.Marker({ element: img, rotationAlignment: 'map' }).setLngLat(place).addTo(map);
  } catch (e) {
    console.warn('no map', e);
    clearTimeout(giveUp);
    closeMap();
  }
}

/** Metres east and north from one place to another, near enough within a town. */
const metres = ([lng, lat], [toLng, toLat]) => [(toLng - lng) * 111320 * Math.cos(lat * Math.PI / 180), (toLat - lat) * 110574];

function showCar(trip) {
  if (noMap) return;
  if (!trip.position) return void (el('map').hidden = true);
  const to = [trip.position.lng, trip.position.lat];
  el('map').hidden = false;
  const colour = (trip.vehicle || '').split(' ')[0].toLowerCase();
  picture = `/s/assets/cars/${CARS.includes(colour) ? colour : 'white'}.png`;
  if (!place) {
    place = to;
    return void openMap();
  }
  if (!mark) return void (place = to);
  const [east, north] = metres(place, to);
  const far = Math.hypot(east, north);
  if (far > 8) mark.setRotation(Math.atan2(east, north) * 180 / Math.PI); // less is a standing car whose GPS moves
  const still = far > 1000 || matchMedia('(prefers-reduced-motion: reduce)').matches;
  const from = place;
  const start = performance.now();
  cancelAnimationFrame(glide);
  const step = (now) => {
    const t = still ? 1 : Math.min(1, Math.max(0, (now - start) / GLIDE));
    place = [from[0] + (to[0] - from[0]) * t, from[1] + (to[1] - from[1]) * t];
    mark.setLngLat(place);
    if (performance.now() - touchedAt > FOLLOW_AGAIN) map.setCenter(place);
    if (t < 1) glide = requestAnimationFrame(step);
  };
  step(start);
}

function end(title, text) {
  over = true;
  closeMap();
  positionAt = 0;
  failures = 0;
  for (const id of ['plate', 'car', 'fresh']) set(id, '');
  set('title', title);
  set('when', text);
  el('worried').hidden = true;
}

function show(trip) {
  if (!titles[trip.state]) return end('This trip has ended', 'Ask the person who sent the link if you are worried.');
  positionAt = trip.position_at_ms || 0;
  set('title', titles[trip.state]);
  set('when', when(trip));
  set('plate', trip.plate || '');
  const driver = trip.driver_first_name ? `${trip.driver_first_name} is driving.` : '';
  set('car', [trip.vehicle && `${trip.vehicle}.`, driver].filter(Boolean).join(' '));
  el('worried').hidden = false;
  showCar(trip);
}

async function ask() {
  clearTimeout(timer);
  if (over || document.hidden) return;
  try {
    const res = await fetch(`/v1/s/${encodeURIComponent(token)}`, { cache: 'no-store', credentials: 'omit', referrerPolicy: 'no-referrer' });
    if (res.status === 404 || res.status === 422) {
      return end('This link has stopped working', 'The trip has ended, or the person stopped sharing it. Ask them if you are worried.');
    }
    if (!res.ok) throw new Error(String(res.status));
    const trip = await res.json();
    const date = Date.parse(res.headers.get('Date'));
    if (date) ahead = date - Date.now();
    failures = 0;
    show(trip);
  } catch {
    failures += 1;
    if (el('worried').hidden) set('title', 'Cannot open the trip yet');
  }
  showFresh();
  if (!over) timer = setTimeout(ask, Math.min(EVERY * 2 ** failures, SLOWEST));
}

document.addEventListener('visibilitychange', ask);
window.addEventListener('online', ask);
setInterval(() => { if (!over && !document.hidden) showFresh(); }, 1000);
ask();
