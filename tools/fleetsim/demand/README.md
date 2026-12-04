# Demand layers

`fleetsim run -demand <config.json>` draws trip origins and destinations from weighted point layers, each with its
own hourly curve for origins and destinations ([demand.go](demand.go) lists the built-in curves). Without `-demand`,
fleetsim uses the POI file as one flat layer plus 30% background.

| Config | Use |
|---|---|
| [sample.json](sample.json) | Dry runs: the 30-point sample POIs plus background |
| [kv.json](kv.json) | Klang Valley runs for S-04, once the three layer files exist in `data/kv/` |

Every layer file is `name,lat,lng,weight` CSV.

| Layer file | Source | How to build it |
|---|---|---|
| `places.csv` | OpenStreetMap (Geofabrik extract) | [`tools/scripts/build-kv-data.sh`](../../scripts/build-kv-data.sh), which runs `fleetsim pois` |
| `population.csv` | DOSM population by district or mukim (OpenDOSM) | One row per area at its centroid, weight = residents. Finer grids (e.g. a 1 km population raster) can replace it later |
| `stations.csv` | Rail ridership by station, where data.gov.my or Prasarana publishes it | One row per station, weight = average weekday boardings; without station-level data, use OSM stations with equal weights |

The layer weights in `kv.json` are starting assumptions. S-04 reports every result with a sensitivity range (demand
±30%), and the simulator is recalibrated from production trips in the first month.
