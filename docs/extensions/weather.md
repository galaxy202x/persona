# Weather

## Review weather along an itinerary

Ask Assistant “Check the weather during my two stops. Can I move the
walk by up to an hour and still leave 45 minutes to get to the station?”
The itinerary review checks each destination at the time you plan to be
there. Weather between stops and the time needed to travel are not
estimated. Confirm actual transfers, transport and reservations separately.

Use `weather_itinerary` with the stops in travel order. Replace these
example times with dates in the forecast and the points with the actual
locations. The second stop stays fixed because it has no flexibility.

```json
{
  "stops": [
    {
      "label": "Walk",
      "latitude": 52.52,
      "longitude": 13.41,
      "start": "2028-03-06T10:00:00+01:00",
      "end": "2028-03-06T11:15:00+01:00",
      "flex_minutes": 60
    },
    {
      "label": "Station",
      "latitude": 52.525,
      "longitude": 13.369,
      "start": "2028-03-06T12:30:00+01:00",
      "end": "2028-03-06T13:00:00+01:00",
      "transfer_minutes": 45
    }
  ],
  "max_precipitation_percent": 40,
  "mode": "closest"
}
```

### Locations and time

- Use 1–12 non-overlapping stops in up to six locations. Give either an
  explicit coordinate pair or a `city` for each. A saved city with known
  coordinates needs no lookup. Other names go through the
  [Open-Meteo geocoder](https://open-meteo.com/en/docs/geocoding-api).
  Multiple distinct results produce candidate places. Choose the correct
  point and repeat the request. The tool never picks the first ambiguous
  result or assumes the default city for a missing stop.
- Use timestamps with a UTC offset or Z, seconds 00. Each stop can last
  up to 12 elapsed hours. Durations and transfers are compared using real
  instants. After a successful forecast read the stop is shown in the
  returned local time zone. The original offset need not be that zone's.
- Keep a fixed time by omitting `flex_minutes`. Otherwise allow up to
  180 minutes earlier or later in 15-minute increments. Both endpoints
  must remain on their respective original dates in the destination's
  time zone. A stop that has already started cannot be moved.
- From the second stop onward, the default minimum transfer is the full
  gap in the original itinerary. You can supply a different minimum of
  0–1,440 minutes when you know the actual requirement. It cannot exceed
  the gap already present. No allowance is guessed from geography.

### Read the alternatives

Start with the original forecast and reasons for each stop. The units,
hour boundaries and preference thresholds follow the
[single-city comparison](#compare-times-for-an-outing). A proposed
sequence must have complete data for every stop, meet every preference
and leave enough time between consecutive stops.

`closest` minimizes total absolute movement, then the number of changed
stops. `drier` first minimizes the sum of the stops' peak hourly
precipitation percentages, then the sum of their peak gusts. The other
mode's criteria break ties, then the earlier sequence wins. The sums
are used for ordering only. They are neither a trip-wide probability
nor evidence that a route is safe. This tool does not issue warnings.

When a complete sequence cannot be found, `first_blocked_stop` identifies
the first break. A `transfer_conflict` compares the earliest reachable
finish at the preceding stop with the latest matching start at the next.
A negative gap means the intervals overlap. `shortfall_minutes` includes
both that overlap and the required transfer. Other statuses distinguish
an unavailable source, already started stop, insufficient samples and
preferences that could not be met. Review the remaining stop forecasts
separately. No partial sequence is offered as a plan.

Only public city queries and coordinates go to Open-Meteo. Keep private
activity names in `label`. The itinerary, stop times, labels, preferences
and transfer limits stay local to the extension. Repeated forecast points
share one read during the review. Cached forecasts can be reused for ten
minutes. `read_at` is the retrieval time and `as_of` is the comparison
time after all reads. The tool never edits a trip or books an activity.

## Compare times for an outing

Ask Assistant “Which two-hour stretch looks drier for a walk over the next
three days, between 9 in the morning and 6 in the evening?” Or compare two
specific times for the same city, for example a late morning and an afternoon
opening in your itinerary. Provide the actual city or use your default.

Weather uses one hourly forecast for all choices. It ranks complete matches
by the lowest peak hourly precipitation probability, then the lowest peak
gust and finally the earliest start. These are comparisons against your
preferences. They cannot establish safety, provide an official warning or
guarantee the weather at a particular location.

### Daily search

Use `weather_outings` with `hours` for the elapsed length of the activity
(1–12 hours) and optionally `days` for the number of local dates to check
(1–7, default 3, starting today). The default daily window is 08:00–20:00.
`start_hour` ranges from 0 to 23 and `end_hour` from 1 to 24. The latter
is the latest finish. Use 24 for midnight.

```json
{"hours":2,"days":3,"start_hour":9,"end_hour":18,"max_precipitation_percent":25}
```

The search starts at future hourly forecast boundaries and respects the
city's clock changes. Each date lists the number of starts checked, how many
matched and the best match if any. A day can have no time left for the
activity. `best_date` appears only when at least one day has a complete match.
The counts for missing observations and for unmet preferences are separate.
A single candidate can miss several limits.

### Compare exact times

Pass `windows` instead of daily search fields. Supply up to 12 pairs of
`start` and `end` timestamps, each with an explicit UTC offset or `Z`.
Use whole minutes. For example, a 90-minute outing starting on the half hour
can be compared to one starting on the hour.

```json
{
  "city": "Berlin",
  "windows": [
    {"start": "2027-04-10T10:30:00+02:00", "end": "2027-04-10T12:00:00+02:00"},
    {"start": "2027-04-10T14:00:00+02:00", "end": "2027-04-10T15:30:00+02:00"}
  ]
}
```

Replace the example dates with dates in the forecast. Each interval may cross
midnight and last up to 12 elapsed hours. The results keep the original
one-based numbers and show times in the city's time zone. Only matches appear
in `ranked_window_numbers`. Entries already in progress, outside the available
forecast, missing observations or outside preferences stay visible with a reason.

Both modes accept `min_c` and `max_c` in Celsius, `max_gust_kmh` in km/h,
and `max_precipitation_percent` in percent. Limits include the boundary.
Weather compares the original values before converting results to your saved
temperature and wind units.

### What the forecast covers

[Open-Meteo documents the time basis for each field](https://open-meteo.com/en/docs).
For 10:00–11:00, the tool looks up precipitation probability and maximum gusts
reported at 11:00. It checks temperature samples at both endpoints. A partial
hour uses the entire overlapping hour. `sample_from` and `sample_through` show
the boundaries used. The largest hourly probability helps compare options.
Weather does not estimate a combined probability for the whole outing.

Weather requests a fixed eight-day series to include a following boundary
for the last search date. It uses Unix timestamps and the returned time zone.
It sends city coordinates to the forecast provider and may look up a city
name. Candidate times, preferences and itinerary details stay local. The
extension can reuse its forecast for ten minutes and rechecks the current
time on every search. `read_at` is the retrieval time. `as_of` is the
comparison time. Neither is the model's issue time.

## Distinguish missing pollen data from zero

A missing pollen reading for a city means the provider has no value for that
place or hour. A reported zero is an observation. Do not read a missing value as zero.

Check which city and hour you are viewing. The current air quality can be available
even when the forecast lacks pollen observations.

[How Weather reads the forecast](../../extensions/weather/air.go) · [Examples with unavailable readings](../../extensions/weather/air_outlook_test.go)
