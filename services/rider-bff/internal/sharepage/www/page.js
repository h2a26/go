// The page behind a shared link (SAF-FR-04, trust-safety TSD §5.2). It asks for the trip every
// few seconds while someone looks at it, and loads nothing from any other site.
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

function end(title, text) {
  over = true;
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
