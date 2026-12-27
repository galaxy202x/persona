# Choose how to receive household reminders

For shopping and chores, choose a daily notification, to-dos, or both.
Use **Off** if you only want to check the Household page and its badge.

If notifications arrive but to-dos are missing, check whether you granted permission
to manage to-dos. If the timing looks wrong, compare the reminder time with the hub's
time zone. The daily notification becomes eligible after that time.

[Reminder preferences](../../extensions/household/persona-extension.json)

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
