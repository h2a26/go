#!/usr/bin/env python3
"""Writes the Go dashboards for Grafana into dashboards/ (python3 generate.py dashboards). Edit here, not the JSON."""
import json, os, re, sys

OUT = sys.argv[1]
PROM = {"type": "prometheus", "uid": "prometheus"}
LOKI = {"type": "loki", "uid": "loki"}
TEMPO = {"type": "tempo", "uid": "tempo"}
RI = "$__rate_interval"
SVC_FILTER = 'job!~"temporal|otelcol-contrib"'

class Board:
    def __init__(self, uid, title, desc, variables=None, links=True):
        self.uid, self.title, self.desc = uid, title, desc
        self.panels, self.y, self.x, self.rowh, self.id = [], 0, 0, 0, 1
        self.variables = variables or []
        self.links = links

    def row(self, title):
        self.newline()
        self.panels.append({"type": "row", "title": title, "id": self._id(), "collapsed": False,
                            "gridPos": {"x": 0, "y": self.y, "w": 24, "h": 1}, "panels": []})
        self.y += 1

    def newline(self):
        if self.x:
            self.y += self.rowh
        self.x, self.rowh = 0, 0

    def _id(self):
        self.id += 1
        return self.id

    def add(self, p, w, h):
        if self.x + w > 24:
            self.newline()
        p["id"] = self._id()
        p["gridPos"] = {"x": self.x, "y": self.y, "w": w, "h": h}
        self.panels.append(p)
        self.x += w
        self.rowh = max(self.rowh, h)

    def json(self):
        self.newline()
        links = [{"title": "Go dashboards", "type": "dashboards", "tags": ["go"], "asDropdown": True,
                  "includeVars": False, "keepTime": True}] if self.links else []
        return {
            "uid": self.uid, "title": self.title, "description": self.desc, "tags": ["go"],
            "editable": True, "schemaVersion": 39, "version": 1, "refresh": "30s",
            "time": {"from": "now-1h", "to": "now"}, "timezone": "browser",
            "templating": {"list": self.variables}, "links": links, "panels": self.panels,
            "annotations": {"list": []},
        }


def tgt(expr, legend="", instant=False, fmt=None, ds=PROM):
    t = {"datasource": ds, "expr": expr, "legendFormat": legend, "refId": "A"}
    if instant:
        t["instant"], t["range"] = True, False
    if fmt:
        t["format"] = fmt
    return t


def targets(*ts):
    out = []
    for i, t in enumerate(ts):
        t = dict(t)
        t["refId"] = chr(ord("A") + i)
        out.append(t)
    return out


def ts(title, *t, unit="short", desc="", stack=False, min0=True, legend="right", none=""):
    fc = {"defaults": {"unit": unit, "custom": {"lineWidth": 1, "fillOpacity": 10, "showPoints": "never",
                                                "stacking": {"mode": "normal" if stack else "none"}}},
          "overrides": []}
    if min0:
        fc["defaults"]["min"] = 0
    if none:
        fc["defaults"]["noValue"] = none
    return {"type": "timeseries", "title": title, "description": desc, "datasource": PROM,
            "targets": targets(*t), "fieldConfig": fc,
            "options": {"legend": {"displayMode": "table", "placement": legend, "calcs": ["lastNotNull", "max"],
                                   "sortBy": "Max", "sortDesc": True},
                        "tooltip": {"mode": "multi", "sort": "desc"}}}


def stat(title, expr, unit="short", desc="", thresholds=None, decimals=None, color_mode="value"):
    steps = thresholds or [{"color": "green", "value": None}]
    d = {"unit": unit, "thresholds": {"mode": "absolute", "steps": steps}, "color": {"mode": "thresholds"}}
    if decimals is not None:
        d["decimals"] = decimals
    return {"type": "stat", "title": title, "description": desc, "datasource": PROM,
            "targets": targets(tgt(expr, instant=True)),
            "fieldConfig": {"defaults": d, "overrides": []},
            "options": {"reduceOptions": {"calcs": ["lastNotNull"], "fields": "", "values": False},
                        "colorMode": color_mode, "graphMode": "area", "textMode": "value", "justifyMode": "auto"}}


def table(title, expr, desc="", unit="short", rename=None, sortcol="Value"):
    trans = [{"id": "organize", "options": {"excludeByName": {"Time": True}, "renameByName": rename or {}}}]
    return {"type": "table", "title": title, "description": desc, "datasource": PROM,
            "targets": targets(tgt(expr, instant=True, fmt="table")),
            "fieldConfig": {"defaults": {"unit": unit}, "overrides": []},
            "options": {"showHeader": True, "sortBy": [{"displayName": (rename or {}).get(sortcol, sortcol), "desc": True}]},
            "transformations": trans}


def bargauge(title, expr, legend, unit="short", desc=""):
    return {"type": "bargauge", "title": title, "description": desc, "datasource": PROM,
            "targets": targets(tgt(expr, legend, instant=True)),
            "fieldConfig": {"defaults": {"unit": unit, "min": 0, "color": {"mode": "continuous-BlYlRd"}}, "overrides": []},
            "options": {"orientation": "horizontal", "displayMode": "gradient", "showUnfilled": True,
                        "reduceOptions": {"calcs": ["lastNotNull"], "fields": "", "values": False}}}


def logs(title, expr, desc=""):
    return {"type": "logs", "title": title, "description": desc, "datasource": LOKI,
            "targets": [{"datasource": LOKI, "expr": expr, "refId": "A", "queryType": "range"}],
            "options": {"showTime": True, "wrapLogMessage": True, "enableLogDetails": True, "sortOrder": "Descending",
                        "dedupStrategy": "none", "prettifyLogMessage": False}}


def text(title, md):
    return {"type": "text", "title": title, "options": {"mode": "markdown", "content": md}}


def p95(metric, by):
    return f'histogram_quantile(0.95, sum by (le, {by}) (rate({metric}_bucket[{RI}])))'


RED = [{"color": "green", "value": None}, {"color": "red", "value": 0.0001}]

# ---------------------------------------------------------------- 1. System overview
b = Board("go-overview", "Go — System overview",
          "The whole local system at a glance: every service, how they call each other, the apps' HTTP traffic, "
          "gRPC between services, events through Kafka, and warnings and errors from the logs.")
b.row("Health")
b.add(stat("Services reporting", f'count(count by (service_name) (last_over_time(go_goroutine_count{{{SVC_FILTER}}}[1m])))',
           desc="Services that exported metrics in the last minute (15 expected with `make dev-up`).",
           thresholds=[{"color": "red", "value": None}, {"color": "orange", "value": 1}, {"color": "green", "value": 15}]), 4, 4)
b.add(stat("App requests /s", f'sum(rate(rh_bff_request_duration_seconds_count[{RI}]))', unit="reqps",
           desc="HTTP requests to rider-bff, driver-bff and ops-bff."), 4, 4)
b.add(stat("App 5xx", f'(sum(rate(rh_bff_request_duration_seconds_count{{status=~"5.."}}[{RI}])) or vector(0)) / sum(rate(rh_bff_request_duration_seconds_count[{RI}]))',
           unit="percentunit", decimals=2, thresholds=RED, desc="Share of BFF responses that were server errors."), 4, 4)
b.add(stat("gRPC server errors /s", f'sum(rate(rpc_server_call_duration_seconds_count{{rpc_status_code=~"INTERNAL|UNAVAILABLE|DEADLINE_EXCEEDED|UNKNOWN|DATA_LOSS"}}[{RI}])) or vector(0)',
           unit="reqps", thresholds=RED, desc="Calls answered with a server-side failure code (INTERNAL, UNAVAILABLE, DEADLINE_EXCEEDED, UNKNOWN, DATA_LOSS). Expected codes such as NOT_FOUND or FAILED_PRECONDITION are not counted."), 4, 4)
b.add(stat("Oldest unpublished event", 'max(rh_outbox_oldest_unpublished_seconds) or vector(0)', unit="s",
           thresholds=[{"color": "green", "value": None}, {"color": "orange", "value": 5}, {"color": "red", "value": 30}],
           desc="Age of the oldest outbox row not yet relayed to Kafka, across services."), 4, 4)
b.add(stat("Consumer lag (records)", 'sum(kafka_consumer_group_lag_ratio) or vector(0)',
           thresholds=[{"color": "green", "value": None}, {"color": "orange", "value": 100}, {"color": "red", "value": 1000}],
           desc="Records not yet consumed, summed over every consumer group and partition."), 4, 4)
b.add({"type": "nodeGraph", "title": "Service graph (from traces)", "datasource": TEMPO,
       "description": "Who calls whom, built by Tempo from the services' spans: request rate and errors on each edge. Click a node for its traces.",
       "targets": [{"datasource": TEMPO, "queryType": "serviceMap", "refId": "A"}], "options": {}}, 24, 14)
b.row("Apps' HTTP APIs (BFFs)")
b.add(ts("Requests /s by BFF", tgt(f'sum by (service_name) (rate(rh_bff_request_duration_seconds_count[{RI}]))', "{{service_name}}"), unit="reqps"), 8, 8)
b.add(ts("p95 latency by BFF", tgt(p95("rh_bff_request_duration_seconds", "service_name"), "{{service_name}}"), unit="s"), 8, 8)
b.add(ts("Responses by status", tgt(f'sum by (status) (rate(rh_bff_request_duration_seconds_count[{RI}]))', "{{status}}"), unit="reqps", stack=True), 8, 8)
b.add(table("Slowest routes (p95, last 5 min)",
            'topk(15, histogram_quantile(0.95, sum by (le, service_name, method, route) (rate(rh_bff_request_duration_seconds_bucket[5m]))))',
            unit="s", rename={"service_name": "BFF", "method": "Method", "route": "Route", "Value": "p95"}, sortcol="Value"), 12, 9)
b.add(table("Problems returned (time range)", 'topk(15, round(sum by (service_name, type) (increase(rh_bff_problem_total[$__range]))) > 0)',
            desc="RFC 9457 problem types the BFFs answered, by count.",
            rename={"service_name": "BFF", "type": "Problem type", "Value": "Count"}), 12, 9)
b.row("gRPC between services")
b.add(ts("Calls served /s by service", tgt(f'sum by (service_name) (rate(rpc_server_call_duration_seconds_count[{RI}]))', "{{service_name}}"), unit="reqps"), 8, 8)
b.add(ts("p95 server latency by service", tgt(p95("rpc_server_call_duration_seconds", "service_name"), "{{service_name}}"), unit="s"), 8, 8)
b.add(ts("Non-OK answers by code", tgt(f'sum by (service_name, rpc_status_code) (rate(rpc_server_call_duration_seconds_count{{rpc_status_code!="OK"}}[{RI}]))', "{{service_name}} {{rpc_status_code}}"), unit="reqps"), 8, 8)
b.add(table("Slowest methods (p95, last 5 min)",
            'topk(15, histogram_quantile(0.95, sum by (le, service_name, rpc_method) (rate(rpc_server_call_duration_seconds_bucket[5m]))))',
            unit="s", rename={"service_name": "Service", "rpc_method": "Method", "Value": "p95"}), 12, 9)
b.add(table("Busiest calls between services (time range)",
            'topk(15, round(sum by (service_name, rpc_method) (increase(rpc_client_call_duration_seconds_count[$__range]))) > 0)',
            desc="Client side: the caller is the service, the method names the callee.",
            rename={"service_name": "Caller", "rpc_method": "Method", "Value": "Calls"}), 12, 9)
b.row("Events (outbox → Kafka → consumers)")
b.add(ts("Oldest unpublished outbox row", tgt('max by (service_name) (rh_outbox_oldest_unpublished_seconds)', "{{service_name}}"), unit="s"), 8, 8)
b.add(ts("Consumer lag by group", tgt('sum by (group) (kafka_consumer_group_lag_ratio) > 0', "{{group}}"),
         desc="Only groups with lag are drawn."), 8, 8)
b.add(ts("Messages in by topic", tgt(f'sum by (topic) (rate(kafka_partition_current_offset_ratio{{topic!~".*\\\\.dlq\\\\..*|__.*"}}[5m])) > 0', "{{topic}}"), unit="short",
         desc="Records written per second, from the partitions' end offsets."), 8, 8)
b.add(ts("Records processed /s by consumer", tgt(f'sum by (service_name, consumer) (rate(messaging_process_duration_seconds_count[{RI}]))', "{{service_name}}/{{consumer}}"), unit="ops"), 12, 8)
b.add(ts("Records not processed (retried or dead-lettered)", tgt(f'sum by (service_name, consumer, outcome) (rate(messaging_process_duration_seconds_count{{outcome!="ok"}}[{RI}]))', "{{service_name}}/{{consumer}} {{outcome}}"), unit="ops"), 12, 8)
b.row("Logs")
b.add(logs("Warnings and errors, all services", '{service_name=~".+"} | detected_level=~"warn|error"',
           desc="Open a line for its fields; a trace_id links to the trace in Tempo."), 24, 12)
board_overview = b

# ---------------------------------------------------------------- 2. Booking and money
b = Board("go-flows", "Go — Booking, money and safety",
          "The product's flows: quotes and dispatch, the phones' streams, trips, the payment engine and ledger, "
          "and trust and safety.")
b.row("Quote and dispatch")
b.add(ts("Quotes /s by tier", tgt(f'sum by (tier) (rate(rh_pricing_quotes_total[{RI}]))', "{{tier}}"), unit="ops"), 6, 8)
b.add(ts("Quote latency p95", tgt(p95("rh_pricing_quote_latency_seconds", "service_name"), "p95")), 6, 8)
b.add(ts("Surge multiplier applied", tgt(f'histogram_quantile(0.5, sum by (le) (rate(rh_pricing_surge_multiplier_bucket[{RI}])))', "median"),
         tgt(f'histogram_quantile(0.95, sum by (le) (rate(rh_pricing_surge_multiplier_bucket[{RI}])))', "p95"), unit="none", min0=False,
         desc="The multipliers quotes carried."), 6, 8)
b.add(ts("Offers by outcome", tgt(f'sum by (outcome) (increase(rh_dispatch_offers_total[5m]))', "{{outcome}}"),
         desc="Offers in each 5 minutes: sent, accepted, declined, expired, no driver.", stack=True), 6, 8)
b.add(ts("Time to first offer p95", tgt(p95("rh_dispatch_time_to_first_offer_seconds", "tier"), "{{tier}}"), unit="s"), 6, 8)
b.add(ts("Nearby candidates (median)", tgt(f'histogram_quantile(0.5, sum by (le) (rate(rh_dispatch_candidates_count_bucket[{RI}])))', "dispatch"),
         tgt(f'histogram_quantile(0.5, sum by (le) (rate(rh_location_nearby_candidates_bucket[{RI}])))', "location")), 6, 8)
b.add(ts("Trip transitions", tgt(f'sum by (to) (increase(rh_trip_transitions_total[5m]))', "→ {{to}}"), stack=True,
         desc="Trips entering each state, per 5 minutes."), 6, 8)
b.add(ts("Final fare ÷ quote (median)", tgt(f'histogram_quantile(0.5, sum by (le) (rate(rh_pricing_final_vs_quote_ratio_bucket[{RI}])))', "median"),
         unit="none", min0=False), 6, 8)
b.row("Phones: device gateway, push, location, maps")
b.add(ts("Streams opened by protocol", tgt(f'sum by (proto) (increase(rh_gateway_streams_opened_total[5m]))', "{{proto}}")), 6, 8)
b.add(ts("Frames to phones by type", tgt(f'sum by (type) (rate(rh_gateway_frames_total[{RI}]))', "{{type}}"), unit="ops"), 6, 8)
b.add(ts("Push outcomes", tgt(f'sum by (outcome) (rate(rh_push_messages_total[{RI}]))', "{{outcome}}"), unit="ops", stack=True), 6, 8)
b.add(ts("Push delivery p95", tgt(p95("rh_push_delivery_seconds", "service_name"), "p95"), unit="s"), 6, 8)
b.add(ts("Location freshness p95", tgt(p95("rh_location_freshness_seconds", "service_name"), "p95"), unit="s",
         desc="Age of a driver's position when used."), 6, 8)
b.add(ts("Valhalla latency p95", tgt(p95("rh_maps_valhalla_latency_seconds", "endpoint"), "{{endpoint}}"), unit="s"), 6, 8)
b.add(ts("Map-match confidence (median)", tgt(f'histogram_quantile(0.5, sum by (le) (rate(rh_maps_match_confidence_bucket[{RI}])))', "median"), unit="percentunit"), 6, 8)
b.add(ts("Driver pings /s", tgt(f'sum(rate(rh_gateway_points_total[{RI}]))', "pings"), unit="ops"), 6, 8)
b.row("Payment engine and ledger")
b.add(stat("Trial balance (minor units)", 'sum(rh_ledger_trial_balance_minor)', thresholds=[{"color": "green", "value": None}, {"color": "red", "value": 1}],
           desc="Debits minus credits across the ledger: always 0 when the books balance."), 4, 5)
b.add(stat("Ledger invariant violations", 'sum(rh_ledger_invariant_violations) or vector(0)', thresholds=RED), 4, 5)
b.add(stat("Open reconciliation breaks", 'sum(rh_recon_breaks) or vector(0)',
           thresholds=[{"color": "green", "value": None}, {"color": "orange", "value": 1}]), 4, 5)
b.add(stat("Stale submitted instructions", 'sum(rh_payment_instructions_submitted_stale) or vector(0)',
           thresholds=[{"color": "green", "value": None}, {"color": "orange", "value": 1}],
           desc="Payment instructions sent to a rail and not settled in time."), 4, 5)
b.add(stat("Days closed through", 'max(rh_ledger_closed_through_days)', desc="Accounting days closed so far (days since the epoch day of the last close)."), 4, 5)
b.add(stat("Stale receivables", 'sum(rh_ledger_stale_receivables) or vector(0)',
           thresholds=[{"color": "green", "value": None}, {"color": "orange", "value": 1}]), 4, 5)
b.add(ts("Ledger posting lag p95 by journal type", tgt(p95("rh_ledger_posting_lag_seconds", "type"), "{{type}}"), unit="s",
         desc="From the business event to its journal."), 12, 8)
b.add(ts("Reconciliation breaks by kind", tgt('sum by (kind) (rh_recon_breaks) > 0', "{{kind}}"), stack=True), 12, 8)
b.add(ts("Payouts by result", tgt(f'sum by (result) (increase(rh_payouts_total[5m]))', "{{result}}"), stack=True), 8, 8)
b.add(ts("Payout amount (RM, per 5 min)", tgt('sum(increase(rh_payouts_amount_minor_total[5m])) / 100', "RM"), unit="none"), 8, 8)
b.add(ts("Reconciliation runs", tgt(f'sum by (result) (increase(rh_recon_runs_total[5m]))', "{{result}}")), 8, 8)
b.row("Trust and safety")
b.add(ts("SOS", tgt(f'sum by (role) (increase(rh_safety_sos_total[5m]))', "{{role}}")), 6, 8)
b.add(ts("SOS acknowledged p95", tgt(p95("rh_safety_sos_ack_seconds", "service_name"), "p95"), unit="s"), 6, 8)
b.add(ts("Ride check", tgt(f'sum(increase(rh_safety_ridecheck_prompts_total[5m]))', "prompts"),
         tgt(f'sum(increase(rh_safety_ridecheck_escalations_total[5m]))', "escalations")), 6, 8)
b.add(ts("Fraud cases by signal", tgt(f'sum by (signal) (increase(rh_safety_fraud_cases_total[5m]))', "{{signal}}"), stack=True), 6, 8)
board_flows = b

# ---------------------------------------------------------------- 3. Infrastructure
b = Board("go-infra", "Go — Infrastructure",
          "The managed services' local stand-ins: PostgreSQL (Aurora), Kafka (MSK), Valkey (ElastiCache), "
          "Temporal, and the telemetry collector itself.")
b.row("PostgreSQL")
b.add(stat("Connections", 'sum(postgresql_backends)', desc="Open connections (max_connections is 300 locally).",
           thresholds=[{"color": "green", "value": None}, {"color": "orange", "value": 200}, {"color": "red", "value": 270}]), 4, 5)
b.add(stat("Commits /s", f'sum(rate(postgresql_commits_total[{RI}]))', unit="ops"), 4, 5)
b.add(stat("Rollbacks /s", f'sum(rate(postgresql_rollbacks_total[{RI}]))', unit="ops",
           thresholds=[{"color": "green", "value": None}, {"color": "orange", "value": 1}]), 4, 5)
b.add(stat("Database size", 'sum(postgresql_db_size_bytes)', unit="bytes"), 4, 5)
b.add(stat("Pool waits /s", f'sum(rate(rh_db_pool_acquire_waits_total[{RI}])) or vector(0)', unit="ops",
           thresholds=[{"color": "green", "value": None}, {"color": "orange", "value": 1}],
           desc="Services waiting for a free connection in their own pool."), 4, 5)
b.add(stat("Tables", 'sum(postgresql_table_count)'), 4, 5)
b.add(ts("Connections by database", tgt('sum by (postgresql_database_name) (postgresql_backends)', "{{postgresql_database_name}}"), stack=True), 8, 8)
b.add(ts("Rows written /s by database", tgt(f'sum by (postgresql_database_name, operation) (rate(postgresql_operations_total[{RI}]))', "{{postgresql_database_name}} {{operation}}"), unit="ops"), 8, 8)
b.add(ts("Size by database", tgt('sum by (postgresql_database_name) (postgresql_db_size_bytes)', "{{postgresql_database_name}}"), unit="bytes"), 8, 8)
b.add(ts("Service pools: connections in use", tgt('sum by (service_name, db) (rh_db_pool_connections{state="acquired"})', "{{service_name}} ({{db}})"),
         desc="Each service's pool (cap 10 per pool)."), 12, 8)
b.add(table("Largest tables (live rows)", 'topk(20, sum by (postgresql_database_name, postgresql_table_name) (postgresql_rows{state="live", postgresql_table_name!~".*spatial_ref_sys"}))',
            rename={"postgresql_database_name": "Database", "postgresql_table_name": "Table", "Value": "Live rows"}), 12, 8)
b.row("Kafka")
b.add(stat("Brokers", 'max(kafka_brokers)'), 4, 5)
b.add(stat("Topics", 'count(count by (topic) (kafka_topic_partitions{topic!~"__.*"}))'), 4, 5)
b.add(stat("Consumer groups", 'count(count by (group) (kafka_consumer_group_members))'), 4, 5)
b.add(stat("Under-replicated partitions", 'sum(kafka_partition_replicas - kafka_partition_replicas_in_sync) or vector(0)', thresholds=RED), 4, 5)
b.add(stat("Total lag", 'sum(kafka_consumer_group_lag_ratio)',
           thresholds=[{"color": "green", "value": None}, {"color": "orange", "value": 100}, {"color": "red", "value": 1000}]), 8, 5)
b.add(ts("Messages in /s by topic", tgt(f'sum by (topic) (rate(kafka_partition_current_offset_ratio{{topic!~"__.*"}}[5m])) > 0', "{{topic}}")), 12, 9)
b.add(ts("Lag by group and topic", tgt('sum by (group, topic) (kafka_consumer_group_lag_ratio) > 0', "{{group}} ← {{topic}}")), 12, 9)
b.add(table("Dead-letter topics holding records", 'sum by (topic) (kafka_partition_current_offset_ratio{topic=~".*\\\\.dlq\\\\..*"} - kafka_partition_oldest_offset_ratio{topic=~".*\\\\.dlq\\\\..*"}) > 0',
            desc="A record here is one a consumer gave up on (conventions §6). Read it with `make kafka-tail TOPIC=<dlq topic> ARGS=-from-start`.",
            rename={"topic": "DLQ topic", "Value": "Records"}), 24, 6)
b.row("Valkey")
b.add(stat("Commands /s", f'sum(rate(redis_commands_processed_total[{RI}]))', unit="ops"), 4, 5)
b.add(stat("Memory used", 'sum(redis_memory_used_bytes)', unit="bytes"), 4, 5)
b.add(stat("Clients", 'sum(redis_clients_connected)'), 4, 5)
b.add(stat("Keys", 'sum(redis_db_keys)'), 4, 5)
b.add(stat("Hit ratio", f'sum(rate(redis_keyspace_hits_total[5m])) / (sum(rate(redis_keyspace_hits_total[5m])) + sum(rate(redis_keyspace_misses_total[5m])))', unit="percentunit"), 4, 5)
b.add(stat("Evicted keys", 'sum(redis_keys_evicted_total) or vector(0)', thresholds=RED), 4, 5)
b.add(ts("Commands /s", tgt(f'sum(rate(redis_commands_processed_total[{RI}]))', "commands"), unit="ops"), 8, 8)
b.add(ts("Memory", tgt('sum(redis_memory_used_bytes)', "used"), tgt('sum(redis_memory_rss_bytes)', "rss"), unit="bytes"), 8, 8)
b.add(ts("Service-side Valkey latency p95", tgt(p95("valkey_command_duration_seconds", "service_name"), "{{service_name}}"), unit="s",
         desc="Measured by the services' Valkey client."), 8, 8)
b.row("Temporal and the collector")
b.add(ts("Temporal requests /s by operation", tgt(f'sum by (operation) (rate(temporal_request_total[{RI}]))', "{{operation}}"), unit="reqps"), 8, 8)
b.add(ts("Temporal request p95", tgt(p95("temporal_request_latency", "operation"), "{{operation}}"), unit="s"), 8, 8)
b.add(ts("Collector: points accepted vs refused /s",
         tgt(f'sum(rate(otelcol_receiver_accepted_metric_points_total[{RI}]))', "metric points accepted"),
         tgt(f'sum(rate(otelcol_receiver_accepted_spans_total[{RI}]))', "spans accepted"),
         tgt(f'sum(rate(otelcol_receiver_accepted_log_records_total[{RI}]))', "log records accepted"),
         tgt(f'sum(rate(otelcol_receiver_refused_metric_points_total[{RI}])) + sum(rate(otelcol_receiver_refused_spans_total[{RI}]))', "refused"),
         unit="ops"), 8, 8)
board_infra = b

# ---------------------------------------------------------------- 4. Service detail
svc_var = {"name": "service", "label": "Service", "type": "query", "datasource": PROM,
           "query": {"query": f'label_values(go_goroutine_count{{{SVC_FILTER}}}, service_name)', "refId": "q"},
           "definition": f'label_values(go_goroutine_count{{{SVC_FILTER}}}, service_name)',
           "refresh": 2, "sort": 1, "current": {"text": "payments", "value": "payments"}, "includeAll": False, "multi": False}
b = Board("go-service", "Go — Service detail",
          "One service in depth: the calls it serves and makes, its Go runtime, its database pool, its logs and its "
          "slowest traces. Pick the service at the top.", variables=[svc_var])
S = 'service_name="$service"'
b.row("Calls served and made")
b.add(ts("Served /s by method", tgt(f'sum by (rpc_method) (rate(rpc_server_call_duration_seconds_count{{{S}}}[{RI}]))', "{{rpc_method}}"),
         tgt(f'sum by (route) (rate(rh_bff_request_duration_seconds_count{{{S}}}[{RI}]))', "{{route}}"), unit="reqps",
         desc="gRPC methods, or HTTP routes for a BFF."), 12, 9)
b.add(ts("Served p95 by method", tgt(f'histogram_quantile(0.95, sum by (le, rpc_method) (rate(rpc_server_call_duration_seconds_bucket{{{S}}}[{RI}])))', "{{rpc_method}}"),
         tgt(f'histogram_quantile(0.95, sum by (le, route) (rate(rh_bff_request_duration_seconds_bucket{{{S}}}[{RI}])))', "{{route}}"), unit="s"), 12, 9)
b.add(ts("Answers other than OK", tgt(f'sum by (rpc_method, rpc_status_code) (rate(rpc_server_call_duration_seconds_count{{{S}, rpc_status_code!="OK"}}[{RI}]))', "{{rpc_method}} {{rpc_status_code}}"),
         tgt(f'sum by (route, status) (rate(rh_bff_request_duration_seconds_count{{{S}, status!~"2.."}}[{RI}]))', "{{route}} {{status}}"), unit="reqps"), 12, 8)
b.add(ts("Calls made /s by method", tgt(f'sum by (rpc_method) (rate(rpc_client_call_duration_seconds_count{{{S}}}[{RI}]))', "{{rpc_method}}"), unit="reqps",
         desc="Calls this service makes to others."), 12, 8)
b.row("Go runtime")
b.add(ts("Goroutines", tgt(f'sum(go_goroutine_count{{{S}}})', "goroutines")), 6, 7)
b.add(ts("Memory", tgt(f'sum(go_memory_used_bytes{{{S}}})', "used"), tgt(f'sum(go_memory_gc_goal_bytes{{{S}}})', "GC goal"), unit="bytes"), 6, 7)
b.add(ts("Allocation rate", tgt(f'sum(rate(go_memory_allocated_bytes_total{{{S}}}[{RI}]))', "allocated"), unit="Bps"), 6, 7)
b.add(ts("Events consumed /s", tgt(f'sum by (consumer, outcome) (rate(messaging_process_duration_seconds_count{{{S}}}[{RI}]))', "{{consumer}} {{outcome}}"), unit="ops"), 6, 7)
b.row("Database pool")
b.add(ts("Pool connections", tgt(f'sum by (db, state) (rh_db_pool_connections{{{S}}})', "{{db}} {{state}}")), 8, 7)
b.add(ts("Waits for a connection /s", tgt(f'sum by (db) (rate(rh_db_pool_acquire_waits_total{{{S}}}[{RI}]))', "{{db}}"), unit="ops"), 8, 7)
b.add(ts("Outbox: oldest unpublished", tgt(f'max(rh_outbox_oldest_unpublished_seconds{{{S}}})', "oldest"), unit="s"), 8, 7)
b.row("Logs and traces")
b.add(logs("Logs", '{service_name="$service"}', desc="Every line the service logged in the time range; filter with the level buttons."), 24, 12)
b.add({"type": "table", "title": "Slowest traces through this service", "datasource": TEMPO,
       "description": "Click a trace ID to open the whole trace across services.",
       "targets": [{"datasource": TEMPO, "queryType": "traceql", "query": '{resource.service.name="$service"}',
                    "limit": 20, "tableType": "traces", "refId": "A"}],
       "options": {"showHeader": True, "sortBy": [{"displayName": "Duration", "desc": True}]},
       "fieldConfig": {"defaults": {}, "overrides": []}}, 24, 10)
board_service = b

# ---------------------------------------------------------------- 5. Flow by flow
# The flows come from tools/sysmap (flows.json): the same endpoints, RPCs, topics and consumer groups as the
# drawings in docs/02-hla/flows.md.
b = Board("go-flow-by-flow", "Go — Flow by flow",
          "One row for each complete flow in docs/02-hla/flows.md: are its steps used, do they fail, are they slow, "
          "is an event waiting. An RPC or a topic that several flows use shows the traffic of them all.")
any_of = lambda names: "|".join(re.escape(n).replace("\\", "\\\\") for n in names)
with open(os.path.join(os.path.dirname(os.path.abspath(__file__)), "flows.json")) as f:
    flows = json.load(f)
for f in flows:
    b.row(f["title"])
    routes = [r.split(" ", 2) for r in f["routes"]]
    sel_http = f'route=~"{any_of(sorted(set(r[2] for r in routes)))}"' if routes else ""
    sel_rpc = f'rpc_method=~".*({any_of(f["rpcs"])})"' if f["rpcs"] else ""
    used, slow, bad = [], [], []
    if routes:
        used.append(tgt(f'sum by (method, route) (rate(rh_bff_request_duration_seconds_count{{{sel_http}}}[{RI}]))', "{{method}} {{route}}"))
        slow.append(tgt(f'histogram_quantile(0.95, sum by (le, method, route) (rate(rh_bff_request_duration_seconds_bucket{{{sel_http}}}[{RI}])))', "{{method}} {{route}}"))
        bad.append(tgt(f'sum by (method, route, status) (rate(rh_bff_request_duration_seconds_count{{{sel_http}, status=~"5.."}}[{RI}]))', "{{method}} {{route}} {{status}}"))
    if f["rpcs"]:
        used.append(tgt(f'sum by (rpc_method) (rate(rpc_server_call_duration_seconds_count{{{sel_rpc}}}[{RI}]))', "{{rpc_method}}"))
        slow.append(tgt(f'histogram_quantile(0.95, sum by (le, rpc_method) (rate(rpc_server_call_duration_seconds_bucket{{{sel_rpc}}}[{RI}])))', "{{rpc_method}}"))
        bad.append(tgt(f'sum by (rpc_method, rpc_status_code) (rate(rpc_server_call_duration_seconds_count{{{sel_rpc}, rpc_status_code=~"INTERNAL|UNAVAILABLE|DEADLINE_EXCEEDED|UNKNOWN|DATA_LOSS"}}[{RI}]))', "{{rpc_method}} {{rpc_status_code}}"))
    w = 6 if f["topics"] else 8
    b.add(ts("Calls /s", *used, unit="reqps", desc=f["why"], legend="bottom"), w, 9)
    b.add(ts("p95", *slow, unit="s", legend="bottom"), w, 9)
    b.add(ts("Errors /s", *bad, unit="reqps", legend="bottom", none="No errors"), w, 9)
    if f["topics"]:
        t = [tgt(f'sum by (topic) (rate(kafka_partition_current_offset_ratio{{topic=~"{any_of(f["topics"])}"}}[5m]))', "{{topic}} /s")]
        if f["groups"]:
            t.append(tgt(f'sum by (group) (kafka_consumer_group_lag_ratio{{group=~"{any_of(f["groups"])}"}}) > 0', "{{group}} waiting"))
        b.add(ts("Events /s, and records waiting", *t, legend="bottom"), 6, 9)
board_flow_by_flow = b

for board, name in [(board_overview, "overview"), (board_flows, "flows"), (board_flow_by_flow, "flow-by-flow"), (board_infra, "infrastructure"), (board_service, "service")]:
    with open(os.path.join(OUT, f"go-{name}.json"), "w") as f:
        json.dump(board.json(), f, indent=1, ensure_ascii=False)
        f.write("\n")
print("ok")
