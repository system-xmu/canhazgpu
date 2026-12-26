'use strict';

const element = id => document.getElementById(id);
const statusInfo = {
    AVAILABLE: ['Available', 'available'],
    IN_USE: ['Reserved', 'in-use'],
    UNRESERVED: ['Unreserved', 'unreserved'],
    FOREIGN: ['Foreign use', 'foreign'],
    ERROR: ['Error', 'error'],
};

let hosts = [];
let refreshInProgress = false;
let reportRequest = 0;

const search = element('search');
const filter = element('status-filter');
const hostCards = element('host-cards');
const reportHost = element('report-host');
const reports = element('reports');
const preferredTheme = window.matchMedia('(prefers-color-scheme: dark)');

function make(tag, value, className) {
    const node = document.createElement(tag);
    if (value !== undefined) node.textContent = value;
    if (className) node.className = className;
    return node;
}

function cell(value, className) {
    const missing = value === undefined || value === null || value === '';
    return make('td', missing ? '—' : value, missing ? [className, 'muted'].filter(Boolean).join(' ') : className);
}

function duration(seconds) {
    seconds = Math.max(0, Math.floor(seconds));
    const hours = Math.floor(seconds / 3600);
    const minutes = Math.floor(seconds / 60) % 60;
    const remaining = seconds % 60;
    if (hours >= 24) return Math.floor(hours / 24) + 'd ' + (hours % 24) + 'h';
    if (hours) return hours + 'h ' + minutes + 'm';
    if (minutes) return minutes + 'm ' + remaining + 's';
    return remaining + 's';
}

function age(timestamp, now) {
    return duration((now - Date.parse(timestamp)) / 1000);
}

function displayStatus(gpu) {
    return gpu.status === 'IN_USE' && gpu.foreign_users?.length ? 'FOREIGN' : gpu.status;
}

function badge(status) {
    const [label, className] = Object.hasOwn(statusInfo, status) ? statusInfo[status] : ['Unknown', ''];
    return make('span', label, ('badge ' + className).trimEnd());
}

function gpuDetails(gpu, now) {
    const td = make('div', undefined, 'details');
    const append = (value, className) => td.append(make('p', value, className));

    switch (gpu.status) {
        case 'AVAILABLE':
            append(gpu.last_released ? 'Free for ' + age(gpu.last_released, now) : 'Never used');
            break;
        case 'IN_USE':
            if (gpu.expiry_time) {
                const remaining = (Date.parse(gpu.expiry_time) - now) / 1000;
                append(remaining > 0 ? 'Expires in ' + duration(remaining) : 'Expired');
            } else if (gpu.last_heartbeat) {
                append('Heartbeat ' + age(gpu.last_heartbeat, now) + ' ago');
            } else {
                append(gpu.reservation_type === 'manual' ? 'Manual reservation' : 'Active');
            }
            if (gpu.idle_seconds >= 60 && gpu.idle_timeout_seconds) {
                const remaining = gpu.idle_timeout_seconds - gpu.idle_seconds;
                append(remaining > 0 ? 'Idle ' + duration(gpu.idle_seconds) + ' · releases in ' + duration(remaining) : 'Idle · releasing', 'subtext');
            }
            if (gpu.booking_id) append('Scheduled booking', 'subtext');
            if (gpu.foreign_users?.length) append('Used by ' + gpu.foreign_users.join(', '), 'subtext');
            break;
        case 'UNRESERVED':
            append('No reservation');
            break;
        case 'ERROR':
            append(gpu.error || 'GPU status unavailable');
            break;
        default:
            append('—', 'muted');
    }

    if (gpu.processes?.length) {
        const details = make('details');
        const first = gpu.processes[0];
        let label = 'PID ' + first.pid;
        if (first.elapsed_seconds) label += ' · ' + duration(first.elapsed_seconds);
        if (gpu.processes.length > 1) label += ' · +' + (gpu.processes.length - 1);
        details.append(make('summary', label));
        const list = make('ul', undefined, 'process-list');
        for (const process of gpu.processes) {
            const fields = [
                'PID ' + process.pid,
                process.process_name?.split('/').pop(),
                process.user,
                process.elapsed_seconds ? duration(process.elapsed_seconds) : '',
                Number.isInteger(process.memory_mb) ? process.memory_mb + ' MB' : '',
            ];
            list.append(make('li', fields.filter(Boolean).join(' · ')));
        }
        details.append(list);
        td.append(details);
    } else if (gpu.process_info) {
        append(gpu.process_info, 'subtext');
    } else {
        const count = gpu.validation_info?.match(/(\d+) processes?/i)?.[1];
        if (count) append(count + (count === '1' ? ' process' : ' processes'), 'subtext');
    }
    return td;
}

const dayFormat = new Intl.DateTimeFormat('en-CA', {timeZone: 'Asia/Shanghai', dateStyle: 'medium'});
const clockOptions = {timeZone: 'Asia/Shanghai', hour: '2-digit', minute: '2-digit', hourCycle: 'h23'};
const timeFormat = new Intl.DateTimeFormat('en-GB', clockOptions);
const exactTimeFormat = new Intl.DateTimeFormat('en-GB', {...clockOptions, second: '2-digit'});
const fullTime = value => dayFormat.format(new Date(value)) + ' ' + timeFormat.format(new Date(value));
const exactTime = value => dayFormat.format(new Date(value)) + ' ' + exactTimeFormat.format(new Date(value));
const bandLabels = {released: 'Released', current: 'Reserved', remaining: 'Remaining reservation', booking: 'Upcoming booking'};
const sourceLabels = {status: 'Live status', schedule: 'Schedule', history: 'History', queue: 'Queue'};
const palette = [255, 35, 155, 305, 80, 210, 5, 120, 275, 55, 180, 330, 100, 230, 350, 140];
let userColors = new Map();

function updateUserColors() {
    const users = new Set();
    for (const {statuses, timeline, queue} of hosts) {
        for (const gpu of statuses || []) {
            for (const user of [gpu.user, ...(gpu.unreserved_users || []), ...(gpu.foreign_users || [])]) {
                if (user) users.add(user);
            }
        }
        for (const bands of Object.values(timeline?.bands || {})) {
            for (const {user} of bands) {
                if (user) users.add(user);
            }
        }
        for (const entry of queue?.entries || []) {
            if (entry.user) users.add(entry.user);
        }
        for (const task of queue?.running || []) {
            if (task.user) users.add(task.user);
        }
    }
    const colors = new Map([...userColors].filter(([user]) => users.has(user)));
    const used = new Set(colors.values());
    for (const user of [...users].sort()) {
        if (colors.has(user)) continue;
        let hash = 0;
        for (const char of user) hash = (Math.imul(hash, 31) + char.codePointAt(0)) >>> 0;
        const offset = hash % palette.length;
        const candidates = palette.slice(offset).concat(palette.slice(0, offset));
        let color = candidates[0];
        let bestDistance = -1;
        for (const hue of candidates) {
            const distance = Math.min(360, ...Array.from(used, other => {
                const difference = Math.abs(other - hue);
                return Math.min(difference, 360 - difference);
            }));
            if (distance > bestDistance) {
                bestDistance = distance;
                color = hue;
            }
        }
        colors.set(user, color);
        used.add(color);
    }
    userColors = colors;
}

function colorUser(node, user) {
    if (userColors.has(user)) node.style.setProperty('--user-hue', userColors.get(user));
}

function describeBand(band) {
    return bandLabels[band.kind] + ' · ' + band.user + ' · ' + duration((Date.parse(band.end) - Date.parse(band.start)) / 1000);
}

function timelineBandDetails(band) {
    const fields = [
        ['User', band.user],
        ['Account', band.actual_user],
        ['Reservation', band.reservation_type],
        ['Start', exactTime(band.start)],
        ['End', exactTime(band.end)],
        ['Duration', duration((Date.parse(band.end) - Date.parse(band.start)) / 1000)],
        ['Note', band.note],
        ['Task', band.task_id],
        ['Booking', band.booking_id],
        ['Process', band.pid ? 'PID ' + band.pid : ''],
        ['Expiry', band.expiry_time ? exactTime(band.expiry_time) : ''],
        ['Last heartbeat', band.last_heartbeat ? exactTime(band.last_heartbeat) : ''],
        ['Last activity', band.last_activity ? exactTime(band.last_activity) : ''],
        ['Idle timeout', band.idle_timeout_seconds ? duration(band.idle_timeout_seconds) : ''],
        ['Release reason', band.release_reason],
    ].filter(([, value]) => value);
    const list = make('dl', undefined, 'segment-details');
    for (const [label, value] of fields) {
        const item = make('div');
        item.append(make('dt', label), make('dd', value));
        list.append(item);
    }
    return list;
}

function gpuTimeline(host, gpu, bands, selected) {
    const track = make('div', undefined, 'timeline-track');
    const timeline = host.timeline;
    if (!timeline) return make('p', 'Timeline unavailable', 'lane muted');
    const start = Date.parse(timeline.start);
    const end = Date.parse(timeline.end);
    const toPercent = value => Math.min(100, Math.max(0, 100 * (Date.parse(value) - start) / (end - start)));
    const marker = make('span', undefined, 'snapshot-marker');
    marker.style.left = toPercent(timeline.collected_at) + '%';
    marker.setAttribute('aria-hidden', 'true');
    const laneEnds = [];

    bands.forEach(band => {
        const left = toPercent(band.start);
        const right = toPercent(band.end);
        if (right <= left) return;
        let lane = laneEnds.findIndex(end => end <= left);
        if (lane < 0) lane = laneEnds.length;
        laneEnds[lane] = right;
        const bar = make('button', band.user, 'timeline-band ' + band.kind);
        bar.type = 'button';
        bar.dataset.segment = [band.kind, band.user, band.kind === 'released' || band.kind === 'booking' ? band.start : ''].join('/');
        colorUser(bar, band.user);
        const description = describeBand(band);
        const show = () => {
            selected.closest('.host-card').querySelector('[aria-pressed="true"]')?.setAttribute('aria-pressed', 'false');
            bar.setAttribute('aria-pressed', 'true');
            selected.replaceChildren(make('strong', 'GPU ' + gpu.gpu_id + ' · ' + description), timelineBandDetails(band));
            selected.hidden = false;
        };
        const label = 'GPU ' + gpu.gpu_id + ' · ' + description + ' · ' + exactTime(band.start) + ' to ' + exactTime(band.end);
        bar.setAttribute('aria-label', label);
        bar.setAttribute('aria-pressed', 'false');
        bar.title = label;
        bar.style.left = left + '%';
        bar.style.width = (right - left) + '%';
        bar.style.top = (3 + lane * 25) + 'px';
        bar.addEventListener('focus', show);
        bar.addEventListener('click', show);
        track.append(bar);
    });
    track.style.height = (Math.max(1, laneEnds.length) * 25 + 3) + 'px';
    track.append(marker);
    track.classList.add('lane');
    return track;
}

function gpuRow(host, gpu, bands, selected) {
    const row = make('section', undefined, 'gpu-row');
    row.dataset.gpu = host.host + '/' + gpu.gpu_id;

    const status = displayStatus(gpu);
    const summary = make('div', undefined, 'gpu-summary');
    const title = make('div', undefined, 'gpu-heading');
    const gpuLabel = 'GPU ' + gpu.gpu_id + (gpu.gpu_model ? ' (' + gpu.gpu_model + ')' : '');
    title.append(make('strong', gpuLabel, 'gpu-id'), badge(status));
    const facts = make('div', undefined, 'gpu-facts');
    const users = new Set([gpu.user, ...(gpu.unreserved_users || []), ...(gpu.foreign_users || [])].filter(Boolean));
    for (const user of users) {
        const owner = make('strong', user, 'user-name');
        colorUser(owner, user);
        facts.append(owner);
    }
    const elapsed = Math.max(0, ...(gpu.processes || []).map(process => process.elapsed_seconds || 0));
    if (elapsed) {
        facts.append(make('span', duration(elapsed) + ((gpu.processes?.length || 0) > 1 ? ' longest process' : ' running')));
    } else if (gpu.duration > 0) {
        facts.append(make('span', duration(gpu.duration / 1e9) + ' reserved'));
    } else if (status === 'UNRESERVED' || gpu.processes?.length) {
        facts.append(make('span', 'Process runtime unavailable'));
    }
    const next = bands.find(band => band.kind === 'booking' && Date.parse(band.start) > Date.parse(host.timeline.collected_at));
    if (next) {
        const booking = make('span', 'Next ' + timeFormat.format(new Date(next.start)) + ' · ' + next.user, 'next-booking user-name');
        colorUser(booking, next.user);
        facts.append(booking);
    }
    summary.append(title, facts);
    row.append(summary, gpuTimeline(host, gpu, bands, selected));
    return row;
}

function gpuDetailSection(host, gpu, bands, now, openEntries, openProcesses) {
    const key = host.host + '/' + gpu.gpu_id;
    const measured = gpu.validation_info?.match(/\b(\d+)\s*MB\b/i)?.[1];
    const util = Number.isInteger(gpu.utilization_percent) ? gpu.utilization_percent + '%' : '—';
    const details = make('section', undefined, 'gpu-detail');
    details.dataset.gpuDetail = key;
    const model = gpu.gpu_model || '';
    details.append(make('h3', 'GPU ' + gpu.gpu_id + (model ? ' (' + model + ')' : '')));
    const metrics = make('dl', undefined, 'gpu-metrics');
    for (const [label, value] of [
        ['Compute model', gpu.model_info?.model || '—'],
        ['Memory', measured === undefined ? '—' : measured + ' MB'],
        ['Utilization', util],
        ['Reservation', gpu.reservation_type?.toUpperCase() || '—'],
        ['Note', gpu.note || '—'],
    ]) {
        const metric = make('div');
        metric.append(make('dt', label), make('dd', value));
        metrics.append(metric);
    }
    const statusDetails = gpuDetails(gpu, now);
    const processList = statusDetails.querySelector('details');
    if (processList) processList.open = openProcesses.has(key);
    details.append(metrics, statusDetails);
    if (bands.length) {
        const entries = make('details', undefined, 'timeline-entries');
        entries.open = openEntries.has(key);
        entries.append(make('summary', 'Timeline entries (' + bands.length + ')'));
        const list = make('ul');
        for (const band of bands) {
            const description = describeBand(band);
            list.append(make('li', band.note ? description + ' · ' + band.note : description));
        }
        entries.append(list);
        details.append(entries);
    }
    return details;
}

function hostQueueSection(host, now, expandedNotes) {
    const entries = host.queue?.entries || [];
    const running = host.queue?.running || [];
    if (!entries.length && !running.length) return null;

    const items = [];
    entries.forEach((entry, index) => {
        const requestedCount = entry.requested_ids?.length || entry.requested_count || 0;
        let gpus = entry.requested_ids?.length
            ? 'GPU ' + entry.requested_ids.join(', ')
            : requestedCount + (requestedCount === 1 ? ' GPU' : ' GPUs');
        let gpuTitle = 'Requested ' + gpus;
        if (entry.allocated_gpus?.length) {
            gpus += ' (' + entry.allocated_gpus.length + '/' + requestedCount + ' alloc)';
            gpuTitle += ' · Allocated GPU ' + entry.allocated_gpus.join(', ');
        }
        const waited = duration(entry.wait_time_seconds || 0);
        items.push({
            key: host.host + '/q/' + (entry.id || index),
            kind: 'queued',
            state: 'Queue #' + (index + 1),
            user: entry.user,
            gpus,
            gpuTitle,
            time: waited,
            timeTitle: 'Waiting ' + waited,
            taskId: entry.id?.slice(0, 8) || '',
            fullTaskId: entry.id || '',
            note: entry.note || '',
        });
    });

    running.forEach((task, index) => {
        const elapsed = task.start_time ? age(task.start_time, now) : '—';
        let timeTitle = task.start_time ? 'Running ' + elapsed : '';
        if (task.expiry_time) {
            const remaining = (Date.parse(task.expiry_time) - now) / 1000;
            timeTitle += (timeTitle ? ' · ' : '') + (remaining > 0 ? 'Expires in ' + duration(remaining) : 'Expired');
        }
        items.push({
            key: host.host + '/r/' + (task.task_id || index),
            kind: 'running',
            state: task.type === 'manual' ? 'Manual' : 'Running',
            user: task.user,
            gpus: task.gpus?.length ? 'GPU ' + task.gpus.join(', ') : '—',
            gpuTitle: task.gpus?.length ? 'Using GPU ' + task.gpus.join(', ') : '',
            time: elapsed,
            timeTitle,
            taskId: task.task_id?.slice(0, 8) || '',
            fullTaskId: task.task_id || '',
            note: task.note || '',
        });
    });

    const section = make('section', undefined, 'host-tasks');
    section.setAttribute('aria-label', 'Queue and running tasks');
    const table = make('table', undefined, 'task-table');
    const body = table.createTBody();
    for (const item of items) {
        const row = body.insertRow();
        row.className = 'task-row ' + item.kind;
        row.dataset.task = item.key;

        const stateCell = make('td', undefined, 'task-state');
        stateCell.append(make('span', item.state, 'badge ' + item.kind));

        const userCell = make('td', undefined, 'task-user');
        if (item.user) {
            const owner = make('strong', item.user, 'user-name');
            colorUser(owner, item.user);
            userCell.append(owner);
        } else {
            userCell.textContent = '—';
            userCell.classList.add('muted');
        }

        const gpuCell = make('td', item.gpus, 'task-gpus');
        if (item.gpuTitle) gpuCell.title = item.gpuTitle;

        const timeCell = make('td', item.time, 'task-time');
        if (item.timeTitle) timeCell.title = item.timeTitle;

        const idCell = make('td', item.taskId, 'task-id');
        if (item.fullTaskId) idCell.title = 'Task ID: ' + item.fullTaskId;

        const noteCell = make('td', item.note, 'task-note');
        if (item.note) {
            noteCell.title = item.note;
            if (expandedNotes.has(item.key)) noteCell.classList.add('expanded');
            noteCell.addEventListener('click', () => {
                if (window.getSelection()?.toString()) return;
                noteCell.classList.toggle('expanded');
            });
        }

        row.append(stateCell, userCell, gpuCell, timeCell, idCell, noteCell);
    }
    section.append(table);
    return section;
}

function hostCard(host, cards, now, state) {
    const card = make('article', undefined, 'panel host-card');
    card.dataset.host = host.host;
    const heading = make('header', undefined, 'host-heading');
    heading.append(make('h2', host.host));
    card.append(heading);

    if (host.error) {
        heading.append(badge('ERROR'));
    } else {
        const statuses = host.statuses || [];
        const available = statuses.filter(gpu => gpu.status === 'AVAILABLE').length;
        const summary = make('span', undefined, 'host-summary');
        summary.append(statuses.length ? available + ' / ' + statuses.length + ' available' : 'No GPUs reported');
        const queuedCount = host.queue?.entries?.length || 0;
        const runningCount = host.queue?.running?.length || 0;
        if (queuedCount) summary.append(' · ', make('span', queuedCount + ' queued', 'host-summary-queued'));
        if (runningCount) summary.append(' · ' + runningCount + ' running');
        heading.append(summary);
    }

    const issues = host.timeline?.issues || [];
    for (const issue of issues) {
        const freshness = issue.last_success_at ? ' · last successful ' + timeFormat.format(new Date(issue.last_success_at)) : '';
        card.append(make('p', sourceLabels[issue.source] + (freshness ? ' stale' : ' unavailable') +
            freshness + ' · ' + issue.message, 'host-error'));
    }
    if (host.error && !issues.length) card.append(make('p', host.error, 'host-error'));
    const queueSection = hostQueueSection(host, now, state.expandedNotes);
    if (!cards.length) {
        if (queueSection) card.append(queueSection);
        return card;
    }

    const axis = make('div', undefined, 'timeline-axis');
    axis.setAttribute('aria-hidden', 'true');
    for (const [index, tick] of ['04:00', '08:00', '12:00', '16:00', '20:00', '00:00', '04:00'].entries()) {
        const label = make('span', tick);
        label.style.left = (index / 6 * 100) + '%';
        axis.append(label);
    }
    const rows = make('div', undefined, 'gpu-lanes');
    const selected = make('div', undefined, 'segment-info');
    selected.hidden = true;
    const details = make('details', undefined, 'host-details');
    details.open = state.openHosts.has(host.host);
    details.append(make('summary', 'GPU details'));
    const detailGrid = make('div', undefined, 'gpu-detail-grid');
    const sampledAt = Date.parse(host.timeline?.status_at) || now;
    for (const gpu of cards) {
        const bands = host.timeline?.bands[gpu.gpu_id] || [];
        rows.append(gpuRow(host, gpu, bands, selected));
        detailGrid.append(gpuDetailSection(host, gpu, bands, sampledAt, state.openEntries, state.openProcesses));
    }
    details.append(detailGrid);
    card.append(axis, rows, selected);
    if (queueSection) card.append(queueSection);
    card.append(details);
    return card;
}

function render() {
    const query = search.value.trim().toLowerCase();
    const status = filter.value;
    const state = {
        openHosts: new Set(Array.from(hostCards.querySelectorAll('.host-card:has(.host-details[open])'), card => card.dataset.host)),
        openEntries: new Set(Array.from(hostCards.querySelectorAll('.gpu-detail:has(.timeline-entries[open])'), detail => detail.dataset.gpuDetail)),
        openProcesses: new Set(Array.from(hostCards.querySelectorAll('.gpu-detail:has(.details details[open])'), detail => detail.dataset.gpuDetail)),
        expandedNotes: new Set(Array.from(hostCards.querySelectorAll('.task-row:has(.task-note.expanded)'), row => row.dataset.task)),
    };
    const selections = Array.from(hostCards.querySelectorAll('.timeline-band[aria-pressed="true"]'),
        bar => [bar.closest('.gpu-row').dataset.gpu, bar.dataset.segment]);
    const focused = document.activeElement;
    const focusedHost = focused?.closest('.host-card')?.dataset.host;
    const focusedGPU = focused?.closest('.gpu-row')?.dataset.gpu;
    const focusedDetail = focused?.closest('.gpu-detail')?.dataset.gpuDetail;
    const now = Date.now();
    const groups = document.createDocumentFragment();
    for (const host of hosts) {
        const statuses = [...(host.statuses || [])];
        const gpuIDs = new Set(statuses.map(gpu => gpu.gpu_id));
        for (const id of Object.keys(host.timeline?.bands || {}).map(Number)) {
            if (!gpuIDs.has(id)) statuses.push({gpu_id: id, status: 'UNKNOWN'});
        }
        const cards = statuses.filter(gpu => {
            if (status && displayStatus(gpu) !== status && !(status === 'ERROR' && host.error)) return false;
            const occupants = (host.timeline?.bands[gpu.gpu_id] || []).map(band => band.user);
            const values = [host.host, 'GPU ' + gpu.gpu_id, gpu.gpu_model, gpu.model_info?.model, gpu.user,
                gpu.note, ...(gpu.unreserved_users || []), ...(gpu.foreign_users || []), ...occupants];
            return values.some(value => value?.toLowerCase().includes(query));
        });
        const queueMatches = !status && query && [...(host.queue?.entries || []), ...(host.queue?.running || [])].some(item =>
            [item.user, item.id, item.task_id, item.note].some(value => value?.toLowerCase().includes(query)));
        if (cards.length || queueMatches || (!status && host.host.toLowerCase().includes(query) && !host.statuses?.length)
                || (host.error && status === 'ERROR' && host.host.toLowerCase().includes(query))) {
            groups.append(hostCard(host, cards, now, state));
        }
    }
    const empty = element('empty');
    empty.hidden = !!groups.childElementCount;
    empty.textContent = query || status ? 'No GPUs match these filters.' : 'No GPU status available.';
    hostCards.replaceChildren(groups);
    const findSegment = (gpu, segment) => hostCards.querySelector('[data-gpu="' + CSS.escape(gpu) +
        '"] [data-segment="' + CSS.escape(segment) + '"]');
    for (const [gpu, segment] of selections) findSegment(gpu, segment)?.click();
    if (focusedGPU && focused.dataset.segment) {
        findSegment(focusedGPU, focused.dataset.segment)?.focus({preventScroll: true});
    } else if (focusedDetail && focused.matches('summary')) {
        const selector = focused.closest('.timeline-entries') ? '.timeline-entries > summary' : '.details summary';
        hostCards.querySelector('[data-gpu-detail="' + CSS.escape(focusedDetail) + '"] ' + selector)?.focus({preventScroll: true});
    } else if (focusedHost && focused.matches('.host-details > summary')) {
        hostCards.querySelector('[data-host="' + CSS.escape(focusedHost) + '"] .host-details > summary')?.focus({preventScroll: true});
    }
}

async function refresh() {
    if (refreshInProgress) return;
    refreshInProgress = true;
    const button = element('refresh');
    const updated = element('updated');
    button.disabled = true;
    try {
        const response = await fetch('/api/hosts/status', {cache: 'no-store', signal: AbortSignal.timeout(20000)});
        if (response.status === 503 && response.headers.get('Retry-After') === '2') {
            hosts = [];
            render();
            element('timeline-date').textContent = '04:00 to 04:00 · Beijing time';
            for (const id of ['host-count', 'available-count', 'reserved-count', 'alert-count']) element(id).textContent = '—';
            updated.textContent = 'Collecting GPU status…';
            window.setTimeout(() => {
                if (!document.hidden) refresh();
            }, 2000);
            return;
        }
        if (!response.ok) throw new Error((await response.text()).trim() || 'HTTP ' + response.status);
        hosts = await response.json() || [];
        updateUserColors();
        const reporting = hosts.filter(host => !host.error && !host.timeline?.issues?.some(issue => issue.source === 'status'));
        const cards = reporting.flatMap(host => host.statuses || []);
        element('host-count').textContent = reporting.length + ' / ' + hosts.length;
        element('available-count').textContent = cards.filter(gpu => gpu.status === 'AVAILABLE').length;
        element('reserved-count').textContent = cards.filter(gpu => gpu.status === 'IN_USE').length;
        element('alert-count').textContent = cards.filter(gpu => ['UNRESERVED', 'FOREIGN', 'ERROR'].includes(displayStatus(gpu))).length;
        render();
        const selected = reportHost.value;
        reportHost.replaceChildren(...reporting.map(host => {
            const option = make('option', host.host);
            option.value = host.host;
            return option;
        }));
        if (reporting.some(host => host.host === selected)) reportHost.value = selected;
        if (reports.open && selected !== reportHost.value) refreshReport();
        const timeline = hosts.find(host => host.timeline)?.timeline;
        if (timeline) {
            element('timeline-date').textContent = fullTime(timeline.start) + ' to ' + fullTime(timeline.end) + ' · Beijing time';
        }
        const collected = timeline ? timeFormat.format(new Date(timeline.collected_at)) + ' Beijing time' : '—';
        updated.textContent = 'Snapshot ' + collected + ' · ' + cards.length + ' GPUs reporting';
    } catch (error) {
        updated.textContent = 'Refresh failed · ' + error.message + (hosts.length ? ' · showing last update' : '');
    } finally {
        button.disabled = false;
        refreshInProgress = false;
    }
}

function renderTable(container, headers, rows) {
    const result = make('table');
    const top = result.createTHead().insertRow();
    for (const header of headers) {
        const th = make('th', header);
        th.scope = 'col';
        top.append(th);
    }
    const body = result.createTBody();
    for (const values of rows) {
        const row = body.insertRow();
        for (const value of values) row.append(cell(value));
    }
    container.replaceChildren(result);
}

const idleButton = element('report-idle');
const pie = element('report-pie');
const reportTable = element('report-table');
let currentReport = null;

idleButton.addEventListener('click', () => {
    idleButton.ariaPressed = String(idleButton.ariaPressed !== 'true');
    if (currentReport) renderReport(currentReport);
});

function renderReport({data, capacity}) {
    const rows = [...(data.users || [])];
    const reserved = rows.reduce((sum, user) => sum + user.gpu_hours, 0);
    const message = element('report-message');
    message.textContent = data.start_date + ' to ' + data.end_date + ' · ' + data.total_reservations + ' reservations';
    let total = reserved;
    if (idleButton.ariaPressed === 'true') {
        if (capacity > 0 && reserved <= capacity) {
            rows.push({name: 'Idle (est.)', gpu_hours: capacity - reserved, idle: true});
            total = capacity;
            message.textContent += ' · Idle estimates unreserved time using the current GPU count.';
        } else {
            message.textContent += ' · Cannot estimate idle time. Showing reservations only.';
        }
    }
    pie.hidden = !total;
    if (!total) {
        reportTable.replaceChildren();
        message.textContent += ' · No reserved GPU hours in this period.';
        return;
    }

    const hues = [185, 262, 66, 318, 146, 24, 226, 100];
    const stops = [];
    const slices = [];
    const multiple = rows.filter(row => row.gpu_hours > 0).length > 1;
    const label = make('span');
    const value = make('strong');
    const unit = make('span');
    const center = make('div', undefined, 'pie-center');
    center.append(label, value, unit);
    pie.replaceChildren(center);

    let selected;
    function highlight(slice) {
        if (selected === slice) return;
        selected?.row.classList.remove('highlight');
        selected = slice;
        slice?.row.classList.add('highlight');
        label.textContent = slice ? slice.name : 'Reserved';
        value.textContent = slice ? slice.share : reserved.toLocaleString('en-US', {maximumFractionDigits: 2});
        unit.textContent = slice ? slice.hours + ' GPU h' : 'GPU hours';
    }

    renderTable(reportTable, ['User', 'GPU hours', 'Share', 'Run', 'Manual'], rows.map(user => [
        user.name, user.gpu_hours.toFixed(2), (user.gpu_hours / total * 100).toFixed(1) + '%',
        user.run_count, user.manual_count,
    ]));
    let end = 0;
    reportTable.querySelectorAll('tbody tr').forEach((row, index) => {
        const user = rows[index];
        const hue = hues[index] ?? (index * 137.508) % 360;
        const color = user.idle ? 'var(--idle-color)' : 'oklch(var(--slice-lightness) .135 ' + hue + ')';
        const key = make('span', undefined, 'report-key');
        key.style.background = color;
        row.cells[0].prepend(key);

        // Keep separators narrower than even the smallest slice.
        const size = user.gpu_hours / total * 100;
        const gap = multiple ? Math.min(.18, size * .08) : 0;
        if (size > 0) {
            if (multiple) {
                stops.push('var(--surface) ' + end + '%', color + ' ' + (end + gap) + '% ' +
                    (end + size - gap) + '%', 'var(--surface) ' + (end + size) + '%');
            } else {
                stops.push(color + ' 0% 100%');
            }
            end += size;
        }
        const slice = {row, end, name: user.name, hours: row.cells[1].textContent, share: row.cells[2].textContent};
        slices.push(slice);
        row.onpointerenter = () => highlight(slice);
        row.onpointerleave = () => highlight(null);
    });
    pie.style.background = 'conic-gradient(' + stops.join(', ') + ')';
    pie.onpointermove = event => {
        const box = pie.getBoundingClientRect();
        const x = event.clientX - box.left - box.width / 2;
        const y = event.clientY - box.top - box.height / 2;
        const angle = (Math.atan2(x, -y) / (2 * Math.PI) + 1) % 1;
        highlight(Math.hypot(x, y) < box.width * .34 ? null : slices.find(slice => slice.end > angle * 100));
    };
    pie.onpointerleave = () => highlight(null);
    highlight(null);
}

async function refreshReport() {
    if (!reports.open) return;
    const request = ++reportRequest;
    const message = element('report-message');
    currentReport = null;
    pie.hidden = true;
    reportTable.replaceChildren();
    message.textContent = reportHost.value ? 'Loading report…' : 'No reporting hosts available.';
    if (!reportHost.value) return;
    try {
        const query = new URLSearchParams({ host: reportHost.value, days: element('report-days').value });
        const response = await fetch('/api/report?' + query, {
            cache: 'no-store',
            signal: AbortSignal.timeout(20000),
        });
        if (request !== reportRequest) return;
        if (response.status === 401) {
            const loginURL = document.body.dataset.loginUrl;
            if (loginURL) {
                const login = make('a', 'Sign in to view historical reports');
                login.href = loginURL;
                message.replaceChildren(login);
            } else {
                message.textContent = 'Authentication is required to view historical reports.';
            }
            return;
        }
        if (!response.ok) throw new Error((await response.text()).trim() || 'HTTP ' + response.status);
        const data = await response.json();
        if (request !== reportRequest) return;
        const count = hosts.find(host => host.host === reportHost.value)?.statuses?.length || 0;
        currentReport = {data, capacity: count * 24 * Number(query.get('days'))};
        renderReport(currentReport);
    } catch (error) {
        if (request === reportRequest) message.textContent = 'Report unavailable · ' + error.message.split('\n')[0];
    }
}

function setTheme(theme) {
    document.documentElement.dataset.theme = theme;
    element('theme-toggle').textContent = theme === 'dark' ? 'Light mode' : 'Dark mode';
}

setTheme(localStorage.getItem('theme') || (preferredTheme.matches ? 'dark' : 'light'));
preferredTheme.addEventListener('change', event => {
    if (!localStorage.getItem('theme')) setTheme(event.matches ? 'dark' : 'light');
});
element('theme-toggle').addEventListener('click', () => {
    const next = document.documentElement.dataset.theme === 'dark' ? 'light' : 'dark';
    localStorage.setItem('theme', next);
    setTheme(next);
});

search.addEventListener('input', render);
filter.addEventListener('change', render);
element('refresh').addEventListener('click', refresh);
reportHost.addEventListener('change', refreshReport);
element('report-days').addEventListener('change', refreshReport);
reports.addEventListener('toggle', refreshReport);
document.addEventListener('visibilitychange', () => {
    if (!document.hidden) refresh();
});
setInterval(() => {
    if (!document.hidden) refresh();
}, 60000);
setInterval(() => {
    if (!document.hidden && reports.open) refreshReport();
}, 300000);
refresh();
