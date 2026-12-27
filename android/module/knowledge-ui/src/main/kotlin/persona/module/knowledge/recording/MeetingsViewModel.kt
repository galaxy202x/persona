package persona.module.knowledge.recording

import androidx.lifecycle.ViewModel
import androidx.lifecycle.viewModelScope
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.Job
import kotlinx.coroutines.channels.Channel
import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.delay
import kotlinx.coroutines.ensureActive
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.receiveAsFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch
import persona.core.contracts.Hello
import persona.core.contracts.HubScope
import persona.core.contracts.api.KnowledgeConnection
import persona.core.contracts.api.KnowledgeRepository
import persona.core.contracts.api.MEETINGS_JOIN_FEATURE
import persona.core.contracts.generated.MeetingBooking
import persona.core.contracts.generated.MeetingBookingID
import persona.core.contracts.generated.MeetingBookingRepeat
import persona.core.contracts.generated.MeetingBookingRequest
import persona.core.contracts.generated.MeetingBookings
import persona.core.contracts.generated.MeetingCalendarAccess
import persona.core.contracts.generated.MeetingEventID
import persona.core.contracts.generated.MeetingJoin
import persona.core.contracts.generated.MeetingJoinAction
import persona.core.contracts.generated.MeetingJoinID
import persona.core.contracts.generated.MeetingJoinRequest
import persona.core.contracts.generated.MeetingJoinState
import persona.core.contracts.generated.MeetingOccurrence
import persona.core.contracts.generated.MeetingProviderID
import persona.core.contracts.generated.MeetingProviderStatus
import persona.core.contracts.generated.MeetingsErrorCode
import persona.core.contracts.generated.MeetingsUpcoming
import persona.core.contracts.api.hubCodedFailure
import java.time.Instant

/**
 * State machine and polling coordinator for the provider-neutral meetings flow (#33038). The hub decides what matters
 * (providers, overlap, timing, failure words); this keeps what the page shows and polls a waiting join every 15 s while
 * the page is on screen.
 */
internal class MeetingsViewModel(
    private val connection: KnowledgeConnection,
    private val nowMillis: () -> Long = { System.currentTimeMillis() },
    private val waitingPollMillis: Long = MEETINGS_WAITING_POLL_MILLIS,
    private val grantPollMillis: Long = MEETINGS_GRANT_POLL_MILLIS,
    private val grantWaitMillis: Long = MEETINGS_GRANT_WAIT_MILLIS,
) : ViewModel() {

    private val _state = MutableStateFlow(MeetingsUiState())
    val state: StateFlow<MeetingsUiState> = _state.asStateFlow()

    private val _openRecordingEvents = Channel<String>(Channel.BUFFERED)
    val openRecordingEvents = _openRecordingEvents.receiveAsFlow()

    private var currentScope: HubScope? = connection.current.value?.scope
    private var scopeGeneration = 0L
    private var featureEnabled = false
    private var meetingsVisible = false
    private var appForeground = true
    private var joinGeneration = 0L

    /**
     * Bookings read generation, matching the web `bookingsGen`: an answer to a read that started before a cancel
     * was answered is dropped so the stale list can never resurrect a booking the hub already removed.
     */
    private var bookingsGen = 0L

    private var upcomingJob: Job? = null
    private var moreJob: Job? = null
    private var bookingsJob: Job? = null
    private var grantJob: Job? = null
    private var grantPollJob: Job? = null
    private var joinJob: Job? = null
    private var pollJob: Job? = null
    private var pollOnceJob: Job? = null
    private var cancelJoinJob: Job? = null
    private val writeJobs = HashMap<String, Job>()

    init {
        viewModelScope.launch {
            connection.current.collect { repository ->
                val nextScope = repository?.scope
                if (nextScope != currentScope) {
                    currentScope = nextScope
                    resetForScopeChange()
                    if (repository != null && meetingsVisible && featureEnabled) {
                        loadUpcoming(quiet = false)
                        loadBookings()
                    }
                }
                syncLoops()
            }
        }
        viewModelScope.launch {
            connection.events.collect { event ->
                if (event is Hello) {
                    val listed = MEETINGS_JOIN_FEATURE in event.features
                    if (listed) {
                        if (_state.value.hiddenByHub) _state.update { it.copy(hiddenByHub = false) }
                        setFeatureEnabled(true)
                    } else if (event.features.isNotEmpty() && featureEnabled) {
                        setFeatureEnabled(false)
                    }
                }
            }
        }
    }

    private fun repository(): KnowledgeRepository? = connection.current.value

    private fun scopeCurrent(scope: HubScope, generation: Long): Boolean =
        generation == scopeGeneration && currentScope == scope

    // ---- visibility / feature ----

    fun setFeatureEnabled(enabled: Boolean) {
        if (featureEnabled == enabled) return
        featureEnabled = enabled
        if (!enabled) {
            stopJobs()
            _state.update { it.copy(join = null, hiddenByHub = false) }
        } else {
            if (meetingsVisible && _state.value.upcoming !is MeetingsUpcomingState.Ready) {
                loadUpcoming(quiet = false)
            }
            if (meetingsVisible && !_state.value.bookingsLoaded) loadBookings()
        }
        syncLoops()
    }

    fun setMeetingsVisible(visible: Boolean) {
        if (meetingsVisible == visible) return
        meetingsVisible = visible
        if (visible) {
            if (featureEnabled) {
                if (_state.value.upcoming !is MeetingsUpcomingState.Ready) loadUpcoming(quiet = false)
                if (!_state.value.bookingsLoaded) loadBookings()
            }
        }
        syncLoops()
    }

    fun setAppForeground(foreground: Boolean) {
        val resumed = !appForeground && foreground
        appForeground = foreground
        if (resumed && meetingsVisible && featureEnabled) {
            loadUpcoming(quiet = true)
            loadBookings()
            val join = _state.value.join
            if (join?.phase == MeetingsJoinPhase.Waiting && join.joinId != null && !join.cancelling) pollJoinOnce()
        }
        syncLoops()
    }

    fun refresh() {
        if (!meetingsVisible || !featureEnabled) return
        loadUpcoming(quiet = _state.value.upcoming is MeetingsUpcomingState.Ready)
        if (_state.value.tab == MeetingsTab.Booked) loadBookings()
        val join = _state.value.join
        if (join?.phase == MeetingsJoinPhase.Waiting && join.joinId != null && !join.cancelling) pollJoinOnce()
    }

    fun setTab(tab: MeetingsTab) {
        _state.update { it.copy(tab = tab) }
        if (tab == MeetingsTab.Booked && !_state.value.bookingsLoaded && featureEnabled) loadBookings()
    }

    // ---- upcoming ----

    fun loadUpcoming(quiet: Boolean = false) {
        val repo = repository() ?: return
        if (!featureEnabled) return
        val scope = repo.scope
        val scopeGen = scopeGeneration
        upcomingJob?.cancel()
        if (!quiet || _state.value.upcoming !is MeetingsUpcomingState.Ready) {
            _state.update { it.copy(upcoming = MeetingsUpcomingState.Loading) }
        }
        upcomingJob = viewModelScope.launch {
            try {
                val response = repo.meetingsUpcoming(MEETINGS_PAGE_DAYS, null)
                if (!scopeCurrent(scope, scopeGen)) return@launch
                applyUpcoming(response)
                syncLoops()
            } catch (cancelled: CancellationException) {
                currentCoroutineContext().ensureActive()
            } catch (error: Exception) {
                if (!scopeCurrent(scope, scopeGen)) return@launch
                handleUpcomingError(error, quiet)
            }
        }
    }

    private fun applyUpcoming(response: MeetingsUpcoming) {
        val providers = response.providers.mapNotNull(::normalizeProvider)
        val events = response.events.filter(::usableEvent)
        val providerIds = providers.mapTo(HashSet()) { it.provider.raw }
        val now = nowMillis()
        _state.update {
            it.copy(
                upcoming = MeetingsUpcomingState.Ready(
                    providers = providers,
                    events = events,
                    until = response.until,
                    pages = 1,
                    more = false,
                ),
                grantErrors = it.grantErrors - providerIds,
                manualGrants = pruneManualGrants(
                    it.manualGrants,
                    providers.associateBy { p -> p.provider.raw },
                    now,
                ),
            )
        }
    }

    /**
     * Keeps manual guidance only while the provider is still asking for a grant and no grant link has actually been
     * opened; Ready, a pending normal grant, a vanished provider or an expired link drops it (Issue #39762 P1).
     */
    private fun pruneManualGrants(
        grants: Map<String, ManualCalendarGrant>,
        providersById: Map<String, MeetingProviderStatus>,
        now: Long,
    ): Map<String, ManualCalendarGrant> {
        if (grants.isEmpty()) return grants
        return grants.filter { (providerRaw, grant) ->
            val status = providersById[providerRaw]
            status != null &&
                status.calendar == MeetingCalendarAccess.NeedsGrant &&
                status.grantPending != true &&
                !grant.isExpired(now)
        }
    }

    private fun normalizeProvider(p: MeetingProviderStatus): MeetingProviderStatus? {
        if (p.provider.raw.isBlank()) return null
        val calendar = when (p.calendar) {
            MeetingCalendarAccess.Ready -> MeetingCalendarAccess.Ready
            MeetingCalendarAccess.NeedsGrant -> MeetingCalendarAccess.NeedsGrant
            MeetingCalendarAccess.Unavailable -> MeetingCalendarAccess.Unavailable
            is MeetingCalendarAccess.Unknown -> MeetingCalendarAccess.Unavailable
        }
        val link = if (calendar == MeetingCalendarAccess.NeedsGrant && p.grantPending == true) {
            safeExternalWebUrl(p.grantLink)
        } else null
        return p.copy(
            calendar = calendar,
            grantPending = if (link != null) true else p.grantPending,
            grantLink = link,
        )
    }

    private fun usableEvent(e: MeetingOccurrence): Boolean =
        e.provider.raw.isNotBlank() && e.eventId.raw.isNotBlank() &&
            parseMeetingInstant(e.start) != null && parseMeetingInstant(e.end) != null

    private fun handleUpcomingError(error: Exception, quiet: Boolean) {
        val parsed = parseMeetingsError(error)
        if (parsed?.code?.hidesMeetingsEntry() == true || meetingsCollectionMissing(error, parsed)) {
            hideEntry()
            return
        }
        if (!quiet || _state.value.upcoming !is MeetingsUpcomingState.Ready) {
            _state.update { it.copy(upcoming = MeetingsUpcomingState.Failed) }
        }
    }

    fun loadMore() {
        val current = _state.value.upcoming as? MeetingsUpcomingState.Ready ?: return
        val repo = repository() ?: return
        if (!featureEnabled || current.more || current.until.isBlank() || current.pages >= MEETINGS_MAX_PAGES) return
        val scope = repo.scope
        val scopeGen = scopeGeneration
        moreJob?.cancel()
        _state.update {
            val ready = it.upcoming as? MeetingsUpcomingState.Ready ?: return@update it
            it.copy(upcoming = ready.copy(more = true))
        }
        moreJob = viewModelScope.launch {
            try {
                val response = repo.meetingsUpcoming(MEETINGS_PAGE_DAYS, current.until)
                if (!scopeCurrent(scope, scopeGen)) return@launch
                val ready = _state.value.upcoming as? MeetingsUpcomingState.Ready ?: return@launch
                val seen = ready.events.mapTo(HashSet()) { "${it.provider.raw}\n${it.eventId.raw}" }
                val added = response.events.filter(::usableEvent)
                    .filter { "${it.provider.raw}\n${it.eventId.raw}" !in seen }
                _state.update {
                    val r = it.upcoming as? MeetingsUpcomingState.Ready ?: return@update it
                    it.copy(
                        upcoming = r.copy(
                            events = r.events + added,
                            until = response.until.ifBlank { r.until },
                            pages = r.pages + 1,
                            more = false,
                        ),
                    )
                }
            } catch (cancelled: CancellationException) {
                currentCoroutineContext().ensureActive()
            } catch (error: Exception) {
                if (!scopeCurrent(scope, scopeGen)) return@launch
                val parsed = parseMeetingsError(error)
                if (parsed?.code?.hidesMeetingsEntry() == true || meetingsCollectionMissing(error, parsed)) {
                    hideEntry(); return@launch
                }
                _state.update {
                    val r = it.upcoming as? MeetingsUpcomingState.Ready ?: return@update it
                    it.copy(upcoming = r.copy(more = false))
                }
            }
        }
    }

    // ---- calendar grant ----

    fun requestGrant(provider: MeetingProviderID, onOpenLink: (String) -> Unit) {
        val ready = _state.value.upcoming as? MeetingsUpcomingState.Ready ?: return
        val status = ready.providers.firstOrNull { it.provider == provider } ?: return
        if (status.calendar != MeetingCalendarAccess.NeedsGrant) return
        val existingLink = status.grantLink
        if (status.grantPending == true && existingLink != null) {
            onOpenLink(existingLink)
            startGrantPolling(provider)
            return
        }
        val key = "grant:${provider.raw}"
        if (key in _state.value.busy) return
        val repo = repository() ?: return
        val scope = repo.scope
        val scopeGen = scopeGeneration
        val job = viewModelScope.launch {
            _state.update { it.copy(busy = it.busy + key, grantErrors = it.grantErrors - provider.raw) }
            try {
                val answer = repo.meetingsCalendarGrant(provider)
                if (!scopeCurrent(scope, scopeGen)) return@launch
                val link = safeExternalWebUrl(answer.link)
                if (link == null) {
                    clearManualAuthorize(provider)
                    _state.update { it.copy(grantErrors = it.grantErrors + provider.raw) }
                    return@launch
                }
                _state.update { it.copy(manualGrants = it.manualGrants - provider.raw) }
                patchProvider(provider) { it.copy(grantPending = true, grantLink = link) }
                onOpenLink(link)
                startGrantPolling(provider)
            } catch (cancelled: CancellationException) {
                currentCoroutineContext().ensureActive()
            } catch (error: Exception) {
                if (!scopeCurrent(scope, scopeGen)) return@launch
                val parsed = parseMeetingsError(error)
                when {
                    parsed?.code?.hidesMeetingsEntry() == true -> hideEntry()
                    parsed?.code == MeetingsErrorCode.CalendarGrantUnavailable -> {
                        val manual = parsed?.let { manualCalendarGrant(it, nowMillis()) }
                        if (manual != null) {
                            _state.update { current ->
                                val ready = current.upcoming as? MeetingsUpcomingState.Ready
                                current.copy(
                                    upcoming = ready?.copy(
                                        providers = ready.providers.map { status ->
                                            if (status.provider == provider) {
                                                status.copy(
                                                    calendar = MeetingCalendarAccess.NeedsGrant,
                                                    grantPending = false,
                                                    grantLink = null,
                                                )
                                            } else status
                                        },
                                    ) ?: current.upcoming,
                                    manualGrants = current.manualGrants + (provider.raw to manual),
                                    grantErrors = current.grantErrors - provider.raw,
                                )
                            }
                        } else {
                            patchProvider(provider) {
                                it.copy(
                                    calendar = MeetingCalendarAccess.Unavailable,
                                    grantPending = false,
                                    grantLink = null,
                                )
                            }
                            _state.update { current ->
                                current.copy(manualGrants = current.manualGrants - provider.raw)
                            }
                        }
                    }
                    else -> {
                        clearManualAuthorize(provider)
                        _state.update { it.copy(grantErrors = it.grantErrors + provider.raw) }
                    }
                }
            } finally {
                _state.update { it.copy(busy = it.busy - key) }
            }
        }
        writeJobs[key] = job
    }

    fun openGrantLink(provider: MeetingProviderID, onOpenLink: (String) -> Unit) {
        val ready = _state.value.upcoming as? MeetingsUpcomingState.Ready ?: return
        val link = ready.providers.firstOrNull { it.provider == provider }?.grantLink ?: return
        onOpenLink(link)
        startGrantPolling(provider)
    }

    /**
     * Opens the retained one-time `authorize_url` and starts quiet polling. When no usable link is retained (missing,
     * consumed or expired) the UI routes the primary action to [requestGrant] instead.
     */
    fun continueManualGrant(provider: MeetingProviderID, onOpenLink: (String) -> Unit) {
        val grant = _state.value.manualGrants[provider.raw] ?: return
        if (grant.isExpired(nowMillis())) {
            _state.update { current -> current.copy(manualGrants = current.manualGrants - provider.raw) }
            return
        }
        val url = grant.authorizeUrl ?: return
        onOpenLink(url)
        startGrantPolling(provider)
    }

    /** Drops the retained one-time link after a failed exchange so the primary action re-requests a fresh one (P2). */
    private fun clearManualAuthorize(provider: MeetingProviderID) {
        _state.update { current ->
            val grant = current.manualGrants[provider.raw] ?: return@update current
            current.copy(
                manualGrants = current.manualGrants +
                    (provider.raw to grant.copy(authorizeUrl = null)),
            )
        }
    }

    private fun startGrantPolling(provider: MeetingProviderID) {
        grantPollJob?.cancel()
        val deadline = nowMillis() + grantWaitMillis
        grantPollJob = viewModelScope.launch {
            while (nowMillis() < deadline) {
                delay(grantPollMillis)
                val ready = _state.value.upcoming as? MeetingsUpcomingState.Ready ?: break
                val status = ready.providers.firstOrNull { it.provider == provider } ?: break
                if (status.calendar != MeetingCalendarAccess.NeedsGrant) break
                loadUpcoming(quiet = true)
                val after = _state.value.upcoming as? MeetingsUpcomingState.Ready
                if (after?.providers?.firstOrNull { it.provider == provider }?.calendar != MeetingCalendarAccess.NeedsGrant) break
            }
        }
    }

    private fun patchProvider(
        provider: MeetingProviderID,
        transform: (MeetingProviderStatus) -> MeetingProviderStatus,
    ) {
        _state.update { current ->
            val ready = current.upcoming as? MeetingsUpcomingState.Ready ?: return@update current
            current.copy(
                upcoming = ready.copy(
                    providers = ready.providers.map { if (it.provider == provider) transform(it) else it },
                ),
            )
        }
    }

    // ---- bookings ----

    fun loadBookings() {
        val repo = repository() ?: return
        if (!featureEnabled) return
        val scope = repo.scope
        val scopeGen = scopeGeneration
        val mine = ++bookingsGen
        bookingsJob?.cancel()
        bookingsJob = viewModelScope.launch {
            try {
                val response: MeetingBookings = repo.meetingsBookings()
                if (!scopeCurrent(scope, scopeGen) || mine != bookingsGen) return@launch
                _state.update { it.copy(bookings = response.bookings, bookingsLoaded = true, bookingsFailed = false) }
            } catch (cancelled: CancellationException) {
                currentCoroutineContext().ensureActive()
            } catch (error: Exception) {
                if (!scopeCurrent(scope, scopeGen) || mine != bookingsGen) return@launch
                val parsed = parseMeetingsError(error)
                if (parsed?.code?.hidesMeetingsEntry() == true || meetingsCollectionMissing(error, parsed)) {
                    hideEntry(); return@launch
                }
                // Keep the list already shown: the protocol says a failed refresh must never read as an empty list.
                _state.update { it.copy(bookingsFailed = true, bookingsLoaded = true) }
            }
        }
    }

    private fun writeBookingsAfterChange() {
        loadBookings()
        loadUpcoming(quiet = true)
    }

    fun bookEvent(event: MeetingOccurrence, repeat: MeetingBookingRepeat) {
        val key = "book:${event.provider.raw}:${event.eventId.raw}"
        val request = MeetingBookingRequest(
            provider = event.provider,
            eventId = event.eventId,
            repeat = meetingRepeatOrNull(repeat),
        )
        book(key, request)
    }

    fun bookPasted() {
        val form = _state.value.paste
        if (form.input.isBlank()) {
            _state.update { it.copy(paste = it.paste.copy(error = null)) }
            return
        }
        val start = form.startEpochMillis?.let { meetingStartRfc3339(it) }
        val request = MeetingBookingRequest(input = form.input.trim(), start = start)
        book("book:typed", request, onInvalidInput = { words ->
            _state.update { it.copy(paste = it.paste.copy(error = words.ifBlank { null })) }
        })
    }

    private fun book(
        key: String,
        request: MeetingBookingRequest,
        onInvalidInput: ((String) -> Unit)? = null,
    ) {
        if (key in _state.value.busy) return
        val repo = repository() ?: return
        val scope = repo.scope
        val scopeGen = scopeGeneration
        val job = viewModelScope.launch {
            _state.update { it.copy(busy = it.busy + key) }
            try {
                repo.meetingsBook(request)
                if (!scopeCurrent(scope, scopeGen)) return@launch
                writeBookingsAfterChange()
            } catch (cancelled: CancellationException) {
                currentCoroutineContext().ensureActive()
            } catch (error: Exception) {
                if (!scopeCurrent(scope, scopeGen)) return@launch
                val parsed = parseMeetingsError(error)
                if (parsed?.code?.hidesMeetingsEntry() == true || meetingsCollectionMissing(error, parsed)) {
                    hideEntry(); return@launch
                }
                if (onInvalidInput != null && parsed?.code == MeetingsErrorCode.InvalidRequest && request.input != null) {
                    onInvalidInput(meetingsRefusalWords(error))
                } else {
                    showActionError(meetingsRefusalWords(error).ifBlank { null })
                }
            } finally {
                _state.update { it.copy(busy = it.busy - key) }
            }
        }
        writeJobs[key] = job
    }

    fun skipBooking(booking: MeetingBooking, eventId: MeetingEventID? = bookingSkipEventId(booking)) {
        val key = "skip:${booking.id.raw}"
        if (key in _state.value.busy) return
        val repo = repository() ?: return
        val scope = repo.scope
        val scopeGen = scopeGeneration
        val job = viewModelScope.launch {
            _state.update { it.copy(busy = it.busy + key) }
            try {
                repo.meetingsSkipBooking(booking.id, eventId)
                if (!scopeCurrent(scope, scopeGen)) return@launch
                writeBookingsAfterChange()
            } catch (cancelled: CancellationException) {
                currentCoroutineContext().ensureActive()
            } catch (error: Exception) {
                if (!scopeCurrent(scope, scopeGen)) return@launch
                val parsed = parseMeetingsError(error)
                if (parsed?.code?.hidesMeetingsEntry() == true) hideEntry()
                else showActionError(meetingsRefusalWords(error).ifBlank { null })
            } finally {
                _state.update { it.copy(busy = it.busy - key) }
            }
        }
        writeJobs[key] = job
    }

    fun cancelBooking(booking: MeetingBooking, repeat: MeetingBookingRepeat) {
        // The hub cancels exactly the scope the owner was shown; an unknown repeat cannot name it, so never send.
        val allowedRepeat = meetingRepeatOrNull(repeat) ?: return
        // A failed refresh keeps the stale list locked until Retry succeeds; an open confirmation must not bypass it.
        if (_state.value.bookingsFailed) return
        val key = "cancel:${booking.id.raw}"
        if (key in _state.value.busy) return
        val repo = repository() ?: return
        val scope = repo.scope
        val scopeGen = scopeGeneration
        val sent = bookingsGen
        val job = viewModelScope.launch {
            _state.update { it.copy(busy = it.busy + key) }
            try {
                val answer = repo.meetingsCancelBooking(booking.id, allowedRepeat)
                if (!scopeCurrent(scope, scopeGen)) return@launch
                if (sent == bookingsGen) {
                    // The hub's list is newest only when no read started meanwhile; bump the generation so a read
                    // sent before the cancel answer cannot land afterwards and resurrect the booking.
                    bookingsGen++
                    _state.update { it.copy(bookings = answer.bookings, bookingsLoaded = true, bookingsFailed = false) }
                } else {
                    _state.update { st -> st.copy(bookings = st.bookings.filterNot { it.id == booking.id }) }
                    loadBookings()
                }
                loadUpcoming(quiet = true)
            } catch (cancelled: CancellationException) {
                currentCoroutineContext().ensureActive()
            } catch (error: Exception) {
                if (!scopeCurrent(scope, scopeGen)) return@launch
                val parsed = parseMeetingsError(error)
                when (parsed?.code) {
                    MeetingsErrorCode.NotFound -> {
                        _state.update { st -> st.copy(bookings = st.bookings.filterNot { b -> b.id == booking.id }) }
                        loadBookings()
                    }
                    MeetingsErrorCode.BookingChanged -> {
                        loadBookings()
                        loadUpcoming(quiet = true)
                        showActionError(null)
                    }
                    MeetingsErrorCode.Forbidden, MeetingsErrorCode.MeetingsOff -> hideEntry()
                    else -> showActionError(meetingsRefusalWords(error).ifBlank { null })
                }
            } finally {
                _state.update { it.copy(busy = it.busy - key) }
            }
        }
        writeJobs[key] = job
    }

    fun dismissActionError() = _state.update { it.copy(actionError = null) }

    private fun showActionError(words: String?) {
        _state.update { it.copy(actionError = words) }
    }

    // ---- paste form ----

    fun updatePasteInput(raw: String) =
        _state.update { it.copy(paste = it.paste.copy(input = raw, error = null)) }

    fun setPasteStart(epochMillis: Long?) {
        _state.update {
            it.copy(
                paste = it.paste.copy(
                    startEpochMillis = epochMillis,
                    startText = epochMillis?.let { m -> meetingStartRfc3339(m) } ?: "",
                ),
            )
        }
    }

    fun clearPasteStart() = setPasteStart(null)

    /** No start time joins now; a chosen start books ahead. */
    fun submitPaste() {
        val form = _state.value.paste
        if (form.input.isBlank()) return
        if (form.startEpochMillis != null) bookPasted() else joinPasted()
    }

    // ---- joining now ----

    fun joinEvent(event: MeetingOccurrence) {
        if (_state.value.hasActiveJoin) return
        val request = MeetingJoinRequest(provider = event.provider, eventId = event.eventId)
        startJoin(request, title = event.title, provider = event.provider.raw)
    }

    fun joinPasted() {
        val form = _state.value.paste
        if (form.input.isBlank()) return
        val request = MeetingJoinRequest(input = form.input.trim())
        startJoin(request, title = "", provider = "")
    }

    fun updateJoinPasscode(raw: String) {
        _state.update { cur ->
            val join = cur.join ?: return@update cur
            cur.copy(join = join.copy(passcode = raw.take(MEETINGS_PASSCODE_MAX)))
        }
    }

    fun togglePasscode() {
        _state.update { cur ->
            val join = cur.join ?: return@update cur
            cur.copy(join = join.copy(passcodeOpen = !join.passcodeOpen))
        }
    }

    fun retryJoin() {
        val current = _state.value.join ?: return
        val passcode = current.passcode.trim().take(MEETINGS_PASSCODE_MAX).takeIf { it.isNotEmpty() }
        val request = current.request.copy(passcode = passcode)
        startJoin(request, title = current.title, provider = current.provider, replaceFailed = true)
    }

    private fun startJoin(
        request: MeetingJoinRequest,
        title: String,
        provider: String,
        replaceFailed: Boolean = false,
    ) {
        if (_state.value.hasActiveJoin && !replaceFailed) return
        val repo = repository() ?: return
        val scope = repo.scope
        val scopeGen = scopeGeneration
        joinGeneration++
        val generation = joinGeneration
        joinJob?.cancel()
        pollJob?.cancel()
        cancelJoinJob?.cancel()
        // Never keep the passcode inside the stored request.
        val keptRequest = request.copy(passcode = null)
        _state.update {
            it.copy(
                join = MeetingsJoinCard(
                    phase = MeetingsJoinPhase.Joining,
                    request = keptRequest,
                    title = title,
                    provider = provider,
                ),
                paste = it.paste.copy(error = null),
            )
        }
        joinJob = viewModelScope.launch {
            try {
                val answer = repo.meetingsJoin(request)
                if (!scopeCurrent(scope, scopeGen) || generation != joinGeneration) return@launch
                applyJoinAnswer(answer, generation)
            } catch (cancelled: CancellationException) {
                currentCoroutineContext().ensureActive()
            } catch (error: Exception) {
                if (!scopeCurrent(scope, scopeGen) || generation != joinGeneration) return@launch
                applyJoinError(error, request)
            }
        }
    }

    private fun applyJoinError(error: Exception, request: MeetingJoinRequest) {
        val parsed = parseMeetingsError(error)
        val code = parsed?.code
        if (code == MeetingsErrorCode.InvalidRequest && request.input != null) {
            _state.update { it.copy(join = null, paste = it.paste.copy(error = meetingsRefusalWords(error).ifBlank { null })) }
            return
        }
        val hides = code?.hidesMeetingsEntry() == true || meetingsCollectionMissing(error, parsed)
        val note = when (code) {
            MeetingsErrorCode.MeetingsOff -> MeetingsJoinNote.Off
            MeetingsErrorCode.Forbidden -> MeetingsJoinNote.Forbidden
            else -> MeetingsJoinNote.Request
        }
        if (hides) hideEntry()
        _state.update { cur ->
            val existing = cur.join ?: return@update cur
            cur.copy(
                join = existing.copy(
                    phase = MeetingsJoinPhase.Failed,
                    message = meetingsRefusalWords(error),
                    retryable = code == null || code is MeetingsErrorCode.Unknown,
                    action = MeetingJoinAction.None,
                    note = note,
                    cancelling = false,
                ),
            )
        }
    }

    private fun applyJoinAnswer(answer: MeetingJoin, generation: Long) {
        val current = _state.value.join ?: return
        val joinId = answer.joinId ?: current.joinId
        val recordingId = answer.recordingId ?: current.recordingId
        val message = answer.message?.trim().orEmpty()
        val action = answer.action ?: MeetingJoinAction.None
        when (answer.state) {
            MeetingJoinState.Cancelled -> {
                _state.update { it.copy(join = null) }
            }
            MeetingJoinState.Joined -> {
                _state.update {
                    it.copy(
                        join = current.copy(
                            phase = MeetingsJoinPhase.Joined,
                            joinId = joinId,
                            recordingId = recordingId,
                            message = "",
                            retryable = false,
                            action = MeetingJoinAction.None,
                            cancelling = false,
                            cancelError = false,
                        ),
                    )
                }
                recordingId?.raw?.takeIf { it.isNotBlank() }?.let { _openRecordingEvents.trySend(it) }
            }
            MeetingJoinState.Waiting -> {
                _state.update {
                    it.copy(
                        join = current.copy(
                            phase = MeetingsJoinPhase.Waiting,
                            joinId = joinId,
                            recordingId = recordingId,
                            message = message,
                            retryable = false,
                            action = MeetingJoinAction.None,
                            giveUpAt = answer.giveUpAt ?: current.giveUpAt,
                            cancelling = false,
                            cancelError = false,
                        ),
                    )
                }
            }
            MeetingJoinState.Failed,
            is MeetingJoinState.Unknown,
            -> {
                _state.update {
                    it.copy(
                        join = current.copy(
                            phase = MeetingsJoinPhase.Failed,
                            joinId = joinId,
                            recordingId = recordingId,
                            message = message,
                            retryable = answer.retryable == true,
                            action = action.let { a -> if (a is MeetingJoinAction.Unknown) MeetingJoinAction.None else a },
                            cancelling = false,
                            cancelError = false,
                        ),
                    )
                }
            }
        }
        syncLoops()
        if (answer.state == MeetingJoinState.Joined || answer.state == MeetingJoinState.Failed ||
            answer.state == MeetingJoinState.Cancelled
        ) {
            joinMoved()
        }
    }

    fun pollJoinOnce() {
        val join = _state.value.join ?: return
        val joinId = join.joinId ?: return
        if (join.phase != MeetingsJoinPhase.Waiting || join.cancelling) return
        val repo = repository() ?: return
        val scope = repo.scope
        val scopeGen = scopeGeneration
        val generation = joinGeneration
        pollOnceJob?.cancel()
        pollOnceJob = viewModelScope.launch {
            pollJoinInternal(repo, scope, scopeGen, joinId, generation)
        }
    }

    private suspend fun pollJoinInternal(
        repo: KnowledgeRepository,
        scope: HubScope,
        scopeGen: Long,
        joinId: MeetingJoinID,
        generation: Long,
    ) {
        try {
            val answer = repo.meetingsJoinStatus(joinId)
            if (!scopeCurrent(scope, scopeGen) || generation != joinGeneration) return
            if (_state.value.join?.joinId != joinId) return
            applyJoinAnswer(answer, generation)
        } catch (cancelled: CancellationException) {
            currentCoroutineContext().ensureActive()
        } catch (error: Exception) {
            if (!scopeCurrent(scope, scopeGen) || generation != joinGeneration) return
            if (_state.value.join?.joinId != joinId) return
            val parsed = parseMeetingsError(error)
            when {
                parsed?.code == MeetingsErrorCode.NotFound -> {
                    _state.update { it.copy(join = null) }
                    joinMoved()
                }
                parsed?.code?.hidesMeetingsEntry() == true -> hideEntry()
                else -> Unit // transient: try again next tick
            }
        }
    }

    fun cancelJoin() {
        val current = _state.value.join ?: return
        val joinId = current.joinId
        if (joinId == null) {
            leaveJoin(); return
        }
        if (current.cancelling) return
        val repo = repository() ?: return
        val scope = repo.scope
        val scopeGen = scopeGeneration
        val generation = joinGeneration
        cancelJoinJob?.cancel()
        _state.update { st -> st.join?.let { it.copy(cancelling = true, cancelError = false) }?.let { j -> st.copy(join = j) } ?: st }
        cancelJoinJob = viewModelScope.launch {
            var answer: MeetingJoin? = null
            try {
                answer = repo.meetingsCancelJoin(joinId)
            } catch (cancelled: CancellationException) {
                currentCoroutineContext().ensureActive()
            } catch (error: Exception) {
                if (!scopeCurrent(scope, scopeGen) || generation != joinGeneration) return@launch
                if (parseMeetingsError(error)?.code == MeetingsErrorCode.NotFound) {
                    if (_state.value.join?.joinId == joinId) leaveJoin()
                    return@launch
                }
                if (_state.value.join?.joinId == joinId) {
                    _state.update { st -> st.join?.copy(cancelling = false, cancelError = true)?.let { j -> st.copy(join = j) } ?: st }
                }
                return@launch
            }
            if (!scopeCurrent(scope, scopeGen) || generation != joinGeneration) return@launch
            if (_state.value.join?.joinId != joinId) return@launch
            when (answer?.state) {
                MeetingJoinState.Joined -> {
                    applyJoinAnswer(answer, generation)
                    _state.update { st -> st.join?.copy(note = MeetingsJoinNote.Late)?.let { j -> st.copy(join = j) } ?: st }
                }
                MeetingJoinState.Waiting -> applyJoinAnswer(answer, generation)
                else -> leaveJoin()
            }
        }
    }

    fun leaveJoin() {
        joinGeneration++
        joinJob?.cancel()
        pollJob?.cancel()
        pollOnceJob?.cancel()
        cancelJoinJob?.cancel()
        _state.update { it.copy(join = null) }
        syncLoops()
        joinMoved()
    }

    /** The join ended (or left): refresh meeting/booking join markers so Join-now is offered again. */
    private fun joinMoved() {
        if (_state.value.join != null) return
        loadUpcoming(quiet = true)
        loadBookings()
    }

    // ---- loop / teardown ----

    private fun syncLoops() {
        val visible = meetingsVisible && appForeground && currentScope != null && featureEnabled
        val waiting = _state.value.join?.takeIf {
            it.phase == MeetingsJoinPhase.Waiting && it.joinId != null && !it.cancelling
        }
        if (visible && waiting != null) {
            if (pollJob?.isActive != true) {
                val joinId = waiting.joinId!!
                val generation = joinGeneration
                pollJob = viewModelScope.launch {
                    while (true) {
                        delay(waitingPollMillis)
                        val latest = _state.value.join
                        if (latest?.phase != MeetingsJoinPhase.Waiting || latest.joinId != joinId || latest.cancelling) break
                        if (generation != joinGeneration) break
                        val repo = repository() ?: continue
                        if (repo.scope != currentScope) break
                        pollJoinInternal(repo, currentScope!!, scopeGeneration, joinId, generation)
                    }
                }
            }
        } else {
            pollJob?.cancel()
            pollJob = null
        }
    }

    private fun hideEntry() {
        stopJobs()
        _state.update { it.copy(hiddenByHub = true, join = null, busy = emptySet()) }
    }

    private fun stopJobs() {
        joinGeneration++
        upcomingJob?.cancel(); moreJob?.cancel(); bookingsJob?.cancel()
        grantJob?.cancel(); grantPollJob?.cancel(); joinJob?.cancel()
        pollJob?.cancel(); pollOnceJob?.cancel(); cancelJoinJob?.cancel()
        writeJobs.values.forEach { it.cancel() }
        writeJobs.clear()
        upcomingJob = null; moreJob = null; bookingsJob = null
        grantJob = null; grantPollJob = null; joinJob = null
        pollJob = null; pollOnceJob = null; cancelJoinJob = null
    }

    private fun resetForScopeChange() {
        scopeGeneration++
        stopJobs()
        _state.value = MeetingsUiState()
    }

    internal fun closeForTest() {
        meetingsVisible = false
        resetForScopeChange()
    }
}
