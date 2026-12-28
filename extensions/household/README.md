# Household

Household (家庭管家) keeps a home's stock, shopping list, chores and meal plan, and tells you when something runs low, expires or falls due. It shows a page and an overview card in Persona, sends a daily reminder, and gives the assistant tools over the same records. The records are kept in their own space, built on the same ontology kernel as [spaces](../spaces/README.md).

- [Extension guide and configuration](../../docs/extensions/household.md)
- [Plan quantities for a shopping trip](../../docs/extensions/household.md#plan-a-shopping-trip)
- [Fill open meal times from pantry stock](../../docs/extensions/household.md#fill-open-meals-from-the-pantry)
- [Record actual deliveries and keep missing amounts on the list](../../docs/extensions/household.md#receive-a-shopping-order)
- [Compare and record physical stock counts](../../docs/extensions/household.md#count-household-stock)
- [Plan and confirm chore assignments](../../docs/extensions/household.md#share-recurring-chores)
- [Installation](../../docs/installation.md)
- [Development and tests](../../docs/development.md)
- [Manifest](persona-extension.json)
- [Assistant skill](skills/household/SKILL.md)

The Household page, overview card, daily reminder and sixteen Assistant tools share the same records. Six tools read information and ten make changes with owner confirmation. Native tools require Persona hub build `>=202612060546`. The standalone `household mcp` command remains available for direct stdio use.

Ask for advice, preview a receipt import for up to 24 hours, or undo a confirmed import. With measured recipes you can also [plan groceries and record cooking](../../docs/extensions/household.md#plan-groceries-and-record-cooking). Pending shopping reduces what still needs ordering. Recording a cooked meal updates the ingredient counts together.
