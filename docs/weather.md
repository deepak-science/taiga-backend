# Weather

taiga can look up what the weather was for each workout: temperature, dew point, humidity, wind, cloud cover and rain.
It is off unless `weather.provider` is set, because looking it up tells someone else roughly where and when you ran.

## Turning it on

```yaml
weather:
  provider: "open-meteo"
```

or `TAIGA_WEATHER_PROVIDER=open-meteo`. The server needs to reach `archive-api.open-meteo.com` over HTTPS; `weather.base_url` points it somewhere else, such as a self-hosted Open-Meteo.

[Open-Meteo](https://open-meteo.com) needs no key and is free for non-commercial use, within about 10,000 requests a day. taiga asks at most a couple of hundred times an hour.

## What leaves the server

One request per workout and source, carrying:

- the coordinates of the workout's first GPS point, rounded to 0.1° (about 10km);
- the UTC dates the workout spans, widened by a few hours either side; not the time of day;
- the list of values wanted.

No account, no workout, no track. Open-Meteo also sees the server's address, as any site does.

## Which workouts, and when

Weather is fetched only for workouts with a stored track: outdoor runs and walks that count.
Hand-entered workouts, ones without GPS, rides and excluded runs are never asked about.
A workout that had its weather and was later excluded or corrected to another sport keeps it, since it is still what the weather was.
One reprocessed to a different start or end loses its readings and is asked about again.

There are two sources, and a workout keeps the reading from each:

| Source | What it is | Asked |
| --- | --- | --- |
| `openmeteo-era5` | the ERA5 reanalysis, asked for by name | a week after the workout |
| `openmeteo-default` | whatever blend of models Open-Meteo's archive gives unasked | a day after the workout |

The workout's weather is the reading from the first of these it has, so a new run shows the default blend's answer the next day and ERA5's a week later.
The order is `weather.Sources`; M15 in [the roadmap archive](roadmap-archive.md) has the comparison against weather stations behind it.

An hourly sweep queues a `fetch_weather` job for each workout that some source should have by now and doesn't, a hundred workouts per source at a time, newest first, so workouts from before weather was turned on fill in over a few hours.
A source that has nothing for those hours yet is asked again on a later sweep.
A fetch that keeps failing ends up dead under `GET /jobs?state=dead` and is left alone until `POST /jobs/{id}/retry`.
A disabled account's workouts are left out of the sweep and its queued fetches wait, so nothing about them reaches the provider until it's enabled; the sweeps after that fill them in (`docs/admin.md`).

## What's kept

`GET /workouts/{id}/weather` gives the conditions at the start and at the end of the workout, each interpolated between the hours either side, in metric units:

```json
{
  "source": "openmeteo-era5",
  "fetched_at": "2026-11-18T09:00:00Z",
  "start": {"temperature_c": 5.1, "dew_point_c": -2.2, "humidity_pct": 59, "wind_speed_mps": 2.7, "wind_direction_deg": 312, "cloud_cover_pct": 40},
  "end": {"temperature_c": 6.4, "dew_point_c": -2.0, "humidity_pct": 55, "wind_speed_mps": 3.1, "wind_direction_deg": 305, "cloud_cover_pct": 35},
  "precipitation_mm": 0,
  "sources": [...]
}
```

`sources` has every source's reading in the same shape, best first.
`wind_direction_deg` is where the wind comes from, clockwise from north.
`precipitation_mm` is what fell from three hours before the start to the end: the models are poor at rain by the hour, so read it as "a wet outing or not".

How far to trust it: against stations, ERA5's temperature was typically within 1°C, its wind direction within 45° nine times in ten, and its dew point good in humid air but several degrees too humid on hot afternoons in dry country.

## In the workout list

`GET /workouts` gives each workout a `weather` summary for a list column, from the same best source, so a list needs no request per row:

```json
"weather": {"temperature_c": 5.75, "wind_speed_mps": 2.9, "wind_direction_deg": 308.3}
```

`temperature_c` and `wind_speed_mps` are the mean of the start and the end.
`wind_direction_deg` is the direction of the mean of the two wind vectors, so a wind from 350° then 10° reads as about north, not south; it is null when the two cancel (under 0.05 m/s of mean wind, as when it swung right round or there was none).
`weather` is null for a workout no source has answered for.
It is read for the whole page in one query, by the user and the span of the page's start times.

## Filtering by it

`GET /workouts`, `GET /segments/{name}/best`, `GET /routes` and `GET /routes/{id}` take the conditions as well as the window, on that same summary, so what a filter keeps is what the list's weather column shows:

| Parameter | Keeps workouts whose |
| --- | --- |
| `min_temperature_c` | mean temperature is at or above it |
| `max_temperature_c` | mean temperature is below it |
| `min_wind_speed_mps` | mean wind speed is at or above it |
| `max_wind_speed_mps` | mean wind speed is below it |

Each is optional, and they combine with each other and with `from` and `to`. A minimum counts and a maximum doesn't, as `from` and `to` do, so `max_temperature_c=10` and `min_temperature_c=10` split the runs between them.
The best 5k above 25°C is `GET /segments/5k/best?min_temperature_c=25`; a route on cold days is `GET /routes/{id}?max_temperature_c=5`, whose figures and `workouts` are then over those runs alone, as they are over a window's.
A workout no source has answered for is left out by any of them, since nothing says what the weather was.

The units are the summary's: °C and m/s, as everything weather gives, though distances are in miles. A client showing Fahrenheit or mph converts the bound before it asks.
Each is a number no further than 100 from zero (wind speed from 0), and a maximum must be above its minimum; anything else is `400`.
`limit` and `offset` count the workouts that pass, not those before filtering.

The filter is worked out in the server from one read of the window's readings, as the list's summaries are, so the best source is picked in one place (`weather.Rank`) and needs no index of its own.
