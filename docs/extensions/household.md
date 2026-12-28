# Choose how to receive household reminders

For shopping and chores, choose a daily notification, to-dos, or both.
Use **Off** if you only want to check the Household page and its badge.

If notifications arrive but to-dos are missing, check whether you granted permission
to manage to-dos. If the timing looks wrong, compare the reminder time with the hub's
time zone. The daily notification becomes eligible after that time.

[Reminder preferences](../../extensions/household/persona-extension.json)

## Plan a shopping trip

Ask Assistant “I'm buying groceries on Wednesday. Will our rice and
milk last until Friday? We buy rice in 0.4 kg packs and want half a
kilo left over.” Use exact item IDs and units from `household_list`.
For a five-day plan starting on Monday, February 28, 2028, use
`household_status` with the following `supply` field alone. Replace
the dates and IDs with the household's own.

```json
{
  "supply": {
    "days": 5,
    "shop_on": "2028-03-01",
    "items": [
      {"item_id": "e1", "unit": "kg", "pack_size": 0.4, "reserve": 0.5},
      {"item_id": "e2", "unit": "L", "pack_size": 1}
    ]
  }
}
```

Supply planning covers 1–14 household dates including today, with a
shopping date inside that range and up to eight distinct items. Enter
amounts in decimal notation with up to three fractional places and a
maximum of 1,000,000. Omit `unit` only if the saved item has none. Omit
`pack_size` to buy the exact additional quantity. An explicit pack size
must be positive. The final reserve defaults to zero. The ordinary
low-stock alert threshold and refill amount do not set these choices.

### Read shortages and pack sizes

1. Start with today's estimated stock. Existing daily use through today
   has already been deducted. Charge the next daily amount tomorrow and
   add the measured ingredients of each planned meal on its date. If the
   daily allowance already includes those meals, adjust the input records
   before relying on this combined projection.
2. Review `without_trip` for each date. Remaining original stock is
   excluded on the date after its recorded expiry. `short_before_trip`
   needs separate attention. A future order cannot fill a past gap.
3. The `shopping_scenario` assumes known pending quantities and new
   supplies arrive at the start of `shop_on`. It uses the original stock
   first and assumes arrivals remain usable through the last date.
   Review new expiry dates separately on receipt. Only open, explicitly
   linked purchases with known quantities in the same unit can offset
   an addition.
4. Add the shortage from the shopping date onward to any unmet closing
   reserve. Subtract open purchases once. Round only the remaining positive
   amount up to a whole number of packs. `extra_from_rounding` shows that
   difference. `projected_remaining` includes all assumed arrivals.

For example, if 0.3 kg is missing after the trip and a 0.5 kg closing
reserve is still needed, the target is 0.8 kg. An existing 0.25 kg
shopping line leaves 0.55 kg to add. Two 0.4 kg packs supply 0.8 kg,
including 0.25 kg extra, leaving 0.75 kg at the end.

The result marks unknown stock, changed units and missing amounts.
Incomplete ingredient information blocks the affected lines. An undated
meal or a meal whose ingredients cannot be established can affect every
item. Correct those meals before adding supplies. The usual limits of
56 planned meals and 240 ingredient lines apply. More than 128 open lines
for one item require a separate review.

### Add selected purchases

Ask the owner which `can_add` rows to include. Pass the original `supply`
object to `household_restock` with its `revision` and `selected_ids` inside
that object. Each ID must come from the preview and occur once. Review
the amounts, whole packs, existing pending amounts and any earlier
shortage. Choose fewer items if the approval would be too long.

The action checks the plan again under the storage lock and appends one
pending purchase per selected item. Existing purchases, stock, expiry
dates and meals are preserved. The shopping day is a planning assumption.
The action places no order and schedules no delivery. Use the separate
[receipt workflow](#receive-a-shopping-order) when goods actually arrive.
An empty `household_restock` request still applies the standard alerts to
the entire household, so keep the supply selection on every request.

## Receive a shopping order

Ask Assistant “I asked for three bags of rice and brought home two.
Add those two to stock and leave the last bag on my list.” Check the
shopping record and unit first. A shopping request is not proof of a
delivery. Use a [physical count](#count-household-stock) instead if
you know the total now in the cupboard.

For a direct preview use `household_status` with `checkout` alone.
Replace the example IDs with the open purchase IDs from your list.

```json
{
  "checkout": {
    "lines": [
      {"buy_id": "e10", "unit": "bag", "received": 2},
      {"buy_id": "e12", "unit": "kg", "received": 0.625, "close_remainder": true}
    ]
  }
}
```

Each batch can contain one to eight different purchases. Enter the
quantity actually received, greater than zero and at most 1,000,000,
in decimal notation with up to three decimal places. Use the exact
unit on the line and its linked item. Omit the unit only if neither
has one. The tool never converts units.

### Read the preview

- `requested_from` identifies the listed quantity, the linked item's
  refill setting or the default of one. The preview always distinguishes
  this target from `received`.
- If you receive less, `still_wanted` stays open on the original record.
  A separate bought record keeps the actual amount, unit, linked item,
  category and reason. Any private note stays on the original.
- Set `close_remainder` only when you explicitly give up a shortage.
  The original record then closes with the amount received, and the
  preview and receipt report `no_longer_wanted`. A full or larger delivery
  also closes the original. `extra` shows any excess.
- Each tracked stock item receives the total across its lines once,
  after accounting for daily use. The new count date is today. A past
  expiry clears the old date and replaces the expired quantity with the
  amount received. An item expiring today is still counted. Record a new
  expiry separately if needed.
- An untracked item stays untracked. A past expiry is still cleared.
  An unlinked purchase only changes the shopping records.

### Confirm the reviewed batch

The Assistant displays up to 500 characters of a detailed approval.
The preview's `approval` object reports `characters`, `limit` and `fits`
in the current language. If `fits` is false, the full delivery cannot
be confirmed. `fitting_prefix_lines` is the largest number of lines
from the beginning that would fit with their recalculated stock totals.
Zero means even the first line needs a shorter description.

For example, if three of eight lines fit, request a new preview for
those three lines or another smaller group. Review its quantities and
use its new revision. After a save, check remaining purchases again.
Household never splits a delivery automatically or approves a shortened
set of effects. Detailed meal, stock count and chore confirmations
also require all rows and warnings to fit.

Check every line and the stock totals. To accept the example, send
`household_purchase` the same ordered list of purchase IDs, the original
lines and the returned revision. Omit `bought` in this mode.

```json
{
  "ids": ["e10", "e12"],
  "checkout": {
    "lines": [
      {"buy_id": "e10", "unit": "bag", "received": 2},
      {"buy_id": "e12", "unit": "kg", "received": 0.625, "close_remainder": true}
    ],
    "revision": "<revision from the preview>"
  }
}
```

If a line did not arrive, omit it and request a fresh preview. Any
change to the reviewed amounts, relevant records or local date requires
another review. An approval that cannot display every effect requires
a smaller batch. The whole batch is saved together. `bought_id` names
the completed purchase and `open_id` names any remaining line. A
repeated host request with the same request ID and arguments can return
the stored receipt after restart.

For a full purchase at the requested quantity or a decision to skip it,
the original `ids` and `bought` form remains available without `checkout`.

## Count household stock

Ask Assistant “I counted 1.25 kg of flour and no tea bags. How does that
compare with our records?” Choose the exact items and check the saved
units first. No shopping or stock changes occur during the comparison.

The report compares each **physical quantity** with today's estimate on the
household server. For example, if you last counted 2 kg three days ago and
recorded daily use of 0.2 kg, the estimate is 1.4 kg. A physical count of
1.25 kg is 0.15 kg lower. A first count has no previous estimate or difference.
A count of zero is a recorded quantity.

- Check the previous count date, estimated quantity, observed quantity and
  difference. A matching estimate can still be worth recording on a new day.
  An identical count already recorded today needs no further change.
- Review the findings before and after the count. Expiry dates still apply.
  Pending purchases are counted separately and never added to the estimate.
  `would_restock` means the existing restock rule would suggest a purchase
  after this count and there is no open purchase for the item.
- A missing item, a different unit or a count dated in the future needs
  review. The comparison never converts units or subtracts purchases.

**Save a selection.** The confirmation lists each selected item, ID and
change. Saving sets the observed quantities and count date together. Daily
use continues from that day. Locations, daily rates, thresholds, expiry
dates, recipes and purchases stay as they were. To receive an order, use
the purchase flow separately. If a reviewed quantity or the local day
changes, check the counts again.

For a preview, call `household_status` with `stocktake` alone. For example,

```json
{
  "stocktake": {
    "counts": [
      {"item_id": "e2", "unit": "kg", "quantity": 1.25},
      {"item_id": "e3", "quantity": 0}
    ]
  }
}
```

Replace the example IDs with exact values from `household_list`. Supply
one entry per item, up to 24 items. Omit `unit` only for a unitless item.
Use ordinary decimal notation from 0 to 1,000,000 with at most three decimal
places. The estimate and difference can show up to nine decimal places.

After confirmation, call `household_save` with `stocktake` alone. Repeat the
original `counts` in order, and include the preview's `revision` and a list
of 1–12 distinct `selected_ids` inside `stocktake`. Select only rows marked
`can_record`. Shorten the selection if the confirmation cannot show every
line. The normal host request receipt protects retries, including after a
restart. If the result is uncertain, read current quantities before trying
another request.

## Share recurring chores

Ask Assistant to divide the coming week's chores among the people at home.
Give a short name, the minutes each person can spare per day and dates they
are away. For example, “Alex has 30 minutes a day except Wednesday. Sam has
20 minutes a day. Who can take the remaining chores this week?”

The estimate starts today on the Persona server. You can choose 1–14 days
and 1–8 people, each with 1–720 minutes available on a normal day. A day
off gives that person zero available minutes. Names and availability belong
to this request. No calendar, messages or contacts are read.

### Check the load

Each scheduled chore appears once with its estimated dates. The number of
occurrences counts those dates. A job that is three days overdue appears
once today. If it repeats every two days and is completed today, its next
estimated dates are two and four days from now. Real future dates continue
to depend on when someone marks it done. Fractional intervals and durations
round up to whole days and minutes respectively.

Work already assigned to a listed person uses their available minutes
first. A job with no known duration leaves that person's affected day
unavailable for more work. An existing job on a day off can show an
overload. Chores belonging to someone outside the group stay assigned.
Undated chores are counted separately without a time estimate.

For an unassigned recurring chore, the same person must have room on
every estimated date. A 25-minute Wednesday chore cannot go to either
person in the example above. A 15-minute daily chore can go to Sam if
the rest of Sam's schedule allows it.

The planner favors assigning more distinct chores, then covering more
occurrences. For a tie it favors sharing the load relative to each person's
available time, including existing work. It retains up to 32 partial plans
at each step. When the search is limited, another combination may fit
better. Try a shorter interval or adjust availability. The preview accepts
up to 48 scheduled chore records. A longer list or an oversized preview
requires a shorter period.

### Save selected responsibilities

Review each proposed owner before confirming. Saving changes only the
responsible person on each selected chore. The assignment **continues
after the preview period** and remains on future repeats. Change or clear
it later by editing that chore. Due dates and completion history stay
unchanged. Household contacts nobody.

The `household_status` read takes `roster` alone. Set `days` and `people`.
Each entry uses `name`, `daily_minutes` and optional `days_off`. Reported
minutes combine all occurrences in the window. `complete` describes scheduled
work only. `can_assign` means at least one assignment can be saved, even if
other work needs attention.

For a selected save, `household_save` takes `roster` alone, with the original
period and people, the preview's `revision` and 1–12 `assignments`. Each
entry needs `chore_id` and the exact proposed `person`. The calculation is
checked again at save time. A stale preview or an invalid pair saves
nothing. The ordinary status and single-record save calls are unchanged.

## Fill open meals from the pantry

Ask Assistant “Can we plan three dinners from what we already have?
Keep each under 30 minutes and leave Friday’s lunch in place.” Choose up
to seven breakfast, lunch, dinner or snack times in the next 14 days,
including today. Check the dates in the preview. They follow the local
date on the Persona server.

Household considers saved recipes with measured ingredients. By default,
a recipe appears at most once among the new meals. You can allow repeats,
choose up to 24 recipes or set a cooking time limit. A time limit excludes
recipes with no recorded duration. A short list lets you choose which
dishes suit each request. Check ingredients and food safety yourself.

### What the estimate protects

Existing planned and cooked meals keep their times. A canceled meal leaves
its time available. For each proposed dish, available means the estimated
amount left after allowing for daily use, earlier proposals and the needs
of existing planned meals across all 14 days. Pending groceries cannot
supply a meal. A recorded expiry date is the last date on which the estimate
counts that item. Check undated plans separately.

For example, suppose you have 800 g of rice, with 400 g needed tomorrow.
Tonight can use 400 g if there is no other daily use. If daily use is 50 g,
only 350 g is available for tonight’s proposal. If tomorrow’s planned meal
already has a shortage, the proposal must preserve what it can still use.

The planner first tries to fill more slots. To break ties it favors
ingredients expiring within two days of a meal, then a wider variety of
recipes. It compares up to 20,000 candidate assignments. A limited result
may leave room for a better combination. Narrow the list to explore
particular dishes. Check any gaps for occupied slots, missing measurements,
insufficient stock or a repeat limit.

### Save and change a menu

Check the dates, meal times and dishes before approving. Only the listed
proposals are saved. Occupied times and unresolved gaps stay unchanged.
No stock is deducted and no groceries are added. To change your mind,
edit or cancel an individual meal on the Household page. When you actually
cook it, ask Assistant to record cooking.

The `household_meal_suggest` read accepts `menu` alone. Its `slots` list
contains `date` in YYYY-MM-DD form and `slot` set to `breakfast`, `lunch`,
`dinner` or `snack`. Optional fields inside `menu` are `recipe_ids`,
`max_minutes` (1–1440) and `max_per_recipe` (1–7). A preview lists
available and remaining quantities for each ingredient. The latter is the
amount free after that proposal. When `can_save` is true, the
`household_meal_update` action `schedule` needs the same `menu` and
`revision`. A stale approval requires a new preview. Each save checks the
combined grocery forecast before adding any meals.

## Plan groceries and record cooking

People who already keep recipes and planned meals in Household can ask Assistant
to check the next 1–14 days, including today. For example, “Which groceries do
I still need for this week's planned meals?” The calculation uses the hub's
calendar dates and the quantities saved in Household. No order is placed.

1. **Record the amounts for one preparation.** A recipe needs a linked stock
   item for each ingredient. Give Assistant the amount of each in its current
   stock unit. Use positive quantities up to 1,000,000 with at most three decimal
   places. Each recipe supports up to 24 measured ingredients. Review all
   amounts together. A recipe saved before 0.4 still works for suggestions and
   needs measurements before its stock can be allocated.
2. **Check the plan.** The report walks the planned meals by day, meal slot and
   record ID. It subtracts quantities already allocated to earlier meals from the
   item's estimate on that day. The estimate continues to allow for recorded
   daily use. Stock is available through the expiry date and excluded afterwards.
   Undated meals are counted separately. Missing ingredients, changed units or
   unknown quantities need attention before adding groceries.
3. **Review the shopping list.** If two meals need 0.4 kg each and 0.5 kg is
   available, the shortage is 0.3 kg. With 0.1 kg already pending, the proposed
   addition is 0.2 kg. Confirming appends only that amount. Mark each purchase
   as bought when it arrives. A pending purchase never makes a meal ready to cook.
4. **Record cooking.** Select one meal still planned for today. The preview
   checks the stock currently available for that meal and shows each deduction
   and remaining amount. On confirmation, all counts and the meal status change
   in one update. The existing page action for marking a meal done continues to
   change only its status.

The forecast supports up to 56 meals and 240 ingredient lines. A large plan
or approval that cannot fit in full needs a shorter range or shorter names.
Confirming a preview after the day, quantities or relevant records change may
require another preview. No reservation is held until confirmation.

### Assistant and direct tool calls

The original `household_meal_suggest` still accepts `{}` or `limit` for ideas.
Choose one field for a preview. Use the matching `revision` from that response
for `household_meal_update`. The extension rechecks the preview against the
current records in the same storage update.

| Read field | Update action | Additional update fields |
| --- | --- | --- |
| `recipe_id` | `set_amounts` | `recipe_id` and the full `ingredients` list with `item_id`, `unit` and `amount` |
| `days` | `shop` when `can_shop` is true | The same `days` |
| `meal_id` | `cook` when `can_cook` is true | The same `meal_id` |

Persona uses the existing confirmation and request receipt protocol. A retry
with the same request ID and arguments can return the saved outcome after a
restart. The direct stdio command uses the same preview checks. It does not
present Persona's approval card or store hub request IDs.

Amounts use a separate `recipe_amount` record for each linked ingredient in
the same household space. Earlier versions keep their six existing record
types. The separate type avoids adding properties an older recipe schema would
drop. A unit change requires checking the amounts again. The planner never
guesses a conversion or the contents of an unmeasured recipe.
