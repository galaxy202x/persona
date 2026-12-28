package persona.core.hub

import persona.core.contracts.ProtocolCompatibility

internal fun compatibleLookCurrent(current: persona.core.contracts.api.LookCurrent) = current.copy(
    id = ProtocolCompatibility.canonicalBuiltin(current.id),
    effective = ProtocolCompatibility.canonicalBuiltin(current.effective)!!,
)
