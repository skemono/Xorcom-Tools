<script lang="ts">
  import { onDestroy, untrack } from 'svelte'
  import { Events } from '@wailsio/runtime'
  import { ViciListService } from '../../bindings/github.com/skemono/Xorcom-Tools'
  import type { CSVHead, ItemsResult, LoadPreview, ResetPreview } from '../../bindings/github.com/skemono/Xorcom-Tools'
  import type { HopperRow, ListSummary } from '../../bindings/github.com/skemono/Xorcom-Tools/pbx'
  import Icon from '../Icon.svelte'
  import { app, errText, notify, talk } from '../state.svelte'

  let sum = $state<ListSummary | null>(null)
  let sumError = $state('')
  let path = $state('')
  let head = $state<CSVHead | null>(null)
  let phoneCol = $state(-1)
  let nameCol = $state(-1) // -1: the file has no name column
  let loadPv = $state<LoadPreview | null>(null)
  let resetPv = $state<ResetPreview | null>(null)
  let statuses = $state<string[]>([])
  let allStatuses = $state(false) // "Todos": sends the empty list on purpose; no status and no Todos sends nothing
  let result = $state<{ kind: 'load' | 'reset'; r: ItemsResult } | null>(null)
  let hopper = $state<HopperRow[] | null>(null)
  let note = $state('')
  let applying = $state(false)
  let done = $state<number | null>(null)
  let reading = $state<'' | 'summary' | 'file' | 'preview' | 'hopper' | 'start'>('')
  let stopping = $state(false)
  let confirmStart = $state(false)
  let startTimer: ReturnType<typeof setTimeout> | undefined
  const idle = $derived(!app.busy && !reading)

  const NNBSP = String.fromCharCode(0x202f)
  const fmt = (v: number) => String(v).replace(/\B(?=(\d{3})+$)/g, NNBSP)
  const count = (v: number, one: string, many: string) => `${fmt(v)} ${v === 1 ? one : many}`
  const fileName = $derived(path.trim().split(/[\\/]/).pop() ?? '')
  const pbxName = $derived(sum?.pbxName || app.profiles.find((p) => p.profile.id === app.active)?.profile.name || 'la PBX')
  const valid = $derived(loadPv?.plan.valid?.length ?? 0)
  const failed = $derived(result?.r.failed ?? [])
  const canPreviewLoad = $derived(idle && !!head && phoneCol >= 0 && nameCol !== phoneCol)
  const canPreviewReset = $derived(idle && !!sum && (allStatuses || statuses.length > 0))
  // Apply only on a live, non-stale preview (every change below discards it).
  const canApply = $derived(idle && !result && ((!!loadPv && valid > 0) || (!!resetPv && resetPv.total > 0)))
  const waiting = $derived(
    reading === 'summary' ? 'Leyendo el ViciDial…' : reading === 'file' ? 'Leyendo el archivo…' : reading === 'preview' ? 'Preparando la vista previa…'
      : result ? '' : loadPv ? (valid === 0 ? 'No hay teléfonos nuevos para cargar.' : '')
      : resetPv ? '' : head && phoneCol < 0 ? 'Elija la columna del teléfono.' : 'Genere una vista previa de la carga o del reseteo.',
  )

  // Only the newest read may land: a PBX switch mid-read must not show the old PBX.
  let seq = 0
  onDestroy(() => seq++)

  function discard() {
    loadPv = null
    resetPv = null
    result = null
    note = ''
    done = null
    hopper = null
    confirmStart = false
    clearTimeout(startTimer)
  }

  // Every new summary: drop selected statuses that vanished, the old hopper and any armed Arrancar (N may have changed).
  function setSummary(s: ListSummary) {
    sum = s
    statuses = statuses.filter((x) => s.statuses?.some((c) => c.status === x))
    hopper = null
    confirmStart = false
    clearTimeout(startTimer)
  }

  async function loadSummary(manual = false) {
    const mine = ++seq
    discard()
    sumError = ''
    if (!app.active) {
      sum = null
      reading = ''
      return
    }
    reading = 'summary'
    try {
      const s = await talk(ViciListService.Summary())
      if (mine !== seq) return
      setSummary(s)
      if (manual) notify('ok', 'Resumen leído del ViciDial.')
    } catch (e) {
      if (mine !== seq) return
      sum = null
      sumError = errText(e)
      if (!sumError.includes('(F-04)')) notify('fail', `No se pudo leer el resumen: ${sumError}`, 10000)
    } finally {
      if (mine === seq) reading = ''
    }
  }

  // A preview never survives a PBX change.
  let shownPBX: string | null = null
  $effect(() => {
    const id = app.active
    if (id !== shownPBX) {
      shownPBX = id
      sum = null
      head = null
      path = ''
      hopper = null
      statuses = []
      allStatuses = false
      untrack(() => loadSummary())
    }
  })

  async function readFile() {
    const mine = ++seq
    discard()
    head = null
    phoneCol = -1
    nameCol = -1
    if (!path.trim()) return
    reading = 'file'
    try {
      const h = await talk(ViciListService.Columns(path.trim()))
      if (mine !== seq) return
      head = h
      phoneCol = h.phoneCol
    } catch (e) {
      if (mine !== seq) return
      note = errText(e)
      notify('fail', `No se pudo leer el archivo: ${errText(e)}`, 10000)
    } finally {
      if (mine === seq) reading = ''
    }
  }

  async function pick() {
    try {
      const p = await ViciListService.PickCSV()
      if (p) {
        path = p
        await readFile()
      }
    } catch (e) {
      note = errText(e)
      notify('fail', `No se pudo abrir el selector de archivos: ${errText(e)}`, 10000)
    }
  }

  async function previewLoad() {
    if (!canPreviewLoad) return
    const mine = ++seq
    discard()
    reading = 'preview'
    try {
      const p = await talk(ViciListService.PreviewLoad(path.trim(), phoneCol, nameCol))
      if (mine !== seq) return
      loadPv = p
    } catch (e) {
      if (mine !== seq) return
      note = errText(e)
      notify('fail', `No se pudo preparar la vista previa: ${errText(e)}`, 10000)
    } finally {
      if (mine === seq) reading = ''
    }
  }

  async function previewReset() {
    if (!canPreviewReset) return
    const mine = ++seq
    discard()
    reading = 'preview'
    try {
      const p = await talk(ViciListService.PreviewReset(allStatuses ? [] : [...statuses]))
      if (mine !== seq) return
      resetPv = p
    } catch (e) {
      if (mine !== seq) return
      note = errText(e)
      notify('fail', `No se pudo preparar la vista previa: ${errText(e)}`, 10000)
    } finally {
      if (mine === seq) reading = ''
    }
  }

  async function apply() {
    if (!canApply) return
    confirmStart = false
    clearTimeout(startTimer)
    const kind = loadPv ? 'load' : 'reset'
    app.busy = true
    applying = true
    done = null
    note = ''
    const off = Events.On('vicilistas:avance', (e) => (done = e.data as number))
    try {
      const r = await talk(kind === 'load' ? ViciListService.ApplyLoad() : ViciListService.ApplyReset())
      result = { kind, r }
      if (kind === 'reset' && r.failed?.length) notify('fail', `Folio ${r.folio}: el reseteo falló: ${r.failed[0].error}`)
      else if (r.failed?.length) notify('fail', `Folio ${r.folio}: ${count(r.failed.length, 'fila falló', 'filas fallaron')}. Revise el detalle.`)
      else notify('ok', `Folio ${r.folio}: ${kind === 'load' ? `${count(r.done, 'lead cargado', 'leads cargados')}` : `${count(r.done, 'lead reseteado', 'leads reseteados')}`}.`)
    } catch (e) {
      loadPv = null // the Go side claims the preview once: a refused attempt needs a fresh one
      resetPv = null
      note = errText(e)
      notify('fail', `No se pudo aplicar: ${errText(e)}`)
    } finally {
      off()
      applying = false
      app.busy = false
    }
    if (result) await refreshSummary()
  }

  // Re-reads the summary after a run without dropping the result on screen.
  async function refreshSummary() {
    const mine = seq
    try {
      const s = await talk(ViciListService.Summary())
      if (mine === seq) setSummary(s)
    } catch { /* the result stays; Actualizar re-reads */ }
  }

  async function loadHopper() {
    confirmStart = false
    clearTimeout(startTimer)
    const mine = ++seq
    reading = 'hopper'
    try {
      const rows = (await talk(ViciListService.Hopper())) ?? []
      if (mine !== seq) return
      hopper = rows
    } catch (e) {
      if (mine !== seq) return
      notify('fail', `No se pudo leer el hopper: ${errText(e)}`, 10000)
    } finally {
      if (mine === seq) reading = ''
    }
  }

  // Arrancar: step 1 re-reads the summary and asks with the hopper count; step 2 (a separate click) starts the dialer.
  async function startDialer(e: MouseEvent) {
    if (e.detail > 1) return // the second click of a double-click never confirms
    if (!confirmStart) {
      const mine = ++seq
      reading = 'start'
      note = ''
      try {
        const s = await talk(ViciListService.Summary())
        if (mine !== seq) return
        sum = s
        hopper = null
        if (s.hopper === 0) {
          note = 'No hay números en el hopper: cargue o resetee leads'
          return
        }
        confirmStart = true
        clearTimeout(startTimer)
        startTimer = setTimeout(() => (confirmStart = false), 10000)
      } catch (err) {
        if (mine !== seq) return
        note = errText(err)
        notify('fail', `No se pudo leer el resumen: ${errText(err)}`, 10000)
      } finally {
        if (mine === seq) reading = ''
      }
      return
    }
    confirmStart = false
    clearTimeout(startTimer)
    app.busy = true
    try {
      const a = await talk(ViciListService.Start())
      notify('ok', `Folio ${a.folio}: ${a.message}`)
    } catch (err) {
      note = errText(err)
      notify('fail', `No se pudo arrancar: ${errText(err)}`)
    } finally {
      app.busy = false
    }
    await refreshSummary()
  }

  async function stopDialer() {
    if (stopping) return
    seq++ // an Arrancar read still in flight must not re-arm "marcar N" after Detener
    reading = ''
    confirmStart = false
    clearTimeout(startTimer)
    stopping = true
    note = ''
    try {
      const a = await talk(ViciListService.Stop())
      notify('ok', `Folio ${a.folio}: ${a.message}`)
    } catch (err) {
      note = errText(err)
      notify('fail', `No se pudo detener: ${errText(err)}`)
    } finally {
      stopping = false
    }
    await refreshSummary()
  }

  function toggleStatus(s: string, on: boolean) {
    statuses = on ? [...statuses, s] : statuses.filter((x) => x !== s)
    allStatuses = false
    discard()
  }

  const lines = (l: number[] | null) => {
    const a = l ?? []
    return a.slice(0, 100).join(', ') + (a.length > 100 ? ` … (+${fmt(a.length - 100)})` : '')
  }
  const tilts = ['-3deg', '-1.5deg', '-4.5deg']
</script>

<div class="page">
  <h1>Listas ViciDial</h1>
  <p class="lead">Cargue leads, resetee estados y arranque o detenga la marcación de la PBX activa. Nada se escribe hasta Aplicar.</p>

  {#if sumError}
    <p class="notice"><Icon name="alert" /><span>{sumError}</span></p>
    {#if !sumError.includes('(F-04)')}
      <button class="btn retry" onclick={() => loadSummary(true)} disabled={!idle || !app.active}>
        {#if reading === 'summary'}<span class="spin"></span>Leyendo…{:else}<Icon name="refresh" size={18} />Actualizar{/if}
      </button>
    {/if}
  {/if}

  {#if sum}
    <section class="step">
      <h2 class="step-head">Resumen · {pbxName}
        <span class="aside">Sitio {sum.site} · campaña {sum.campaign} · lista {sum.listId}</span>
      </h2>
      <div class="facts">
        <span><b>{fmt(sum.total)}</b> leads</span>
        <span>Hopper <b>{fmt(sum.hopper)}</b></span>
        <span>Llamadas en curso <b>{fmt(sum.liveCalls)}</b></span>
        <span class="stamp mini" class:bad={!sum.agentActive} style:--r="-2deg">Agente remoto {sum.agentActive ? 'ACTIVO' : 'INACTIVO'}</span>
        <button class="btn small" onclick={() => loadSummary(true)} disabled={!idle}>
          {#if reading === 'summary'}<span class="spin"></span>Leyendo…{:else}<Icon name="refresh" size={18} />Actualizar{/if}
        </button>
      </div>
      <p class="hint statuses">
        {#each sum.statuses ?? [] as c (c.status)}<span class="chip">{c.status} <b>{fmt(c.count)}</b></span>{:else}La lista no tiene leads.{/each}
      </p>
    </section>

    <section class="step">
      <h2 class="step-head"><span class="disc">1</span>Cargar leads
        {#if reading === 'file'}<span class="aside doing"><span class="spin"></span>Leyendo el archivo…</span>{/if}</h2>
      <div class="row">
        <label class="sr" for="lead-path">Archivo CSV</label>
        <input id="lead-path" class="control mono" bind:value={path} onchange={readFile} placeholder="C:\…\leads.csv" spellcheck="false" disabled={!idle} />
        <button class="btn" onclick={pick} disabled={!idle}><Icon name="folder" size={18} />Elegir…</button>
      </div>
      {#if head}
        <p class="hint">{fileName} · separador {head.separator === 'tab' ? 'tabulador' : `«${head.separator}»`} · {head.encoding}</p>
        <div class="row cols">
          <label class="field"><span class="field-name">Columna del teléfono</span>
            <select class="control" bind:value={phoneCol} onchange={discard} disabled={!idle}>
              {#if phoneCol < 0}<option value={-1}>Elija una columna…</option>{/if}
              {#each head.header ?? [] as h, i (i)}<option value={i}>{h || `Columna ${i + 1}`}</option>{/each}
            </select>
          </label>
          <label class="field"><span class="field-name">Columna del nombre</span>
            <select class="control" bind:value={nameCol} onchange={discard} disabled={!idle}>
              <option value={-1}>(sin nombre)</option>
              {#each head.header ?? [] as h, i (i)}<option value={i}>{h || `Columna ${i + 1}`}</option>{/each}
            </select>
          </label>
          <button class="btn" onclick={previewLoad} disabled={!canPreviewLoad}>
            {#if reading === 'preview' && !resetPv}<span class="spin"></span>Leyendo…{:else}Vista previa{/if}
          </button>
        </div>
        {#if phoneCol < 0}<p class="hint">Ninguna columna parece de teléfonos: elíjala a mano.</p>{/if}
        {#if nameCol === phoneCol}<p class="hint">El nombre y el teléfono no pueden ser la misma columna.</p>{/if}
        {#if head.sample?.length}
          <table class="lines sample">
            <thead><tr>{#each head.header ?? [] as h, i (i)}<th>{h || `Columna ${i + 1}`}</th>{/each}</tr></thead>
            <tbody>{#each head.sample as r, ri (ri)}<tr>{#each r as c, ci (ci)}<td>{c}</td>{/each}</tr>{/each}</tbody>
          </table>
        {/if}
      {:else}
        <p class="hint">Un teléfono por fila, con o sin nombre. Ejemplo: 55551234.</p>
      {/if}
      {#if loadPv}
        <div class="pv" class:lit={!result}>
          <p class="sum">{count(valid, 'nuevo', 'nuevos')} · {count(loadPv.plan.inList?.length ?? 0, 'ya estaba en la lista', 'ya estaban en la lista')} · {count(loadPv.plan.dupInFile?.length ?? 0, 'repetido en el archivo', 'repetidos en el archivo')} · <span class:bad={(loadPv.plan.invalid?.length ?? 0) > 0}>{count(loadPv.plan.invalid?.length ?? 0, 'inválido', 'inválidos')}</span> → lista {loadPv.listId}</p>
          {#if loadPv.plan.invalid?.length}<p class="hint">Líneas inválidas: {lines(loadPv.plan.invalid)}</p>{/if}
          {#if loadPv.plan.dupInFile?.length}<p class="hint">Líneas repetidas en el archivo: {lines(loadPv.plan.dupInFile)}</p>{/if}
          {#if loadPv.plan.inList?.length}<p class="hint">Líneas que ya estaban en la lista: {lines(loadPv.plan.inList)}</p>{/if}
        </div>
      {/if}
    </section>

    <section class="step">
      <h2 class="step-head"><span class="disc">2</span>Resetear</h2>
      <div class="toggles">
        <label class="check"><input type="checkbox" bind:checked={allStatuses} onchange={() => { if (allStatuses) statuses = []; discard() }} disabled={!idle} /> Todos</label>
        {#each sum.statuses ?? [] as c (c.status)}
          <label class="check"><input type="checkbox" checked={statuses.includes(c.status)} onchange={(e) => toggleStatus(c.status, e.currentTarget.checked)} disabled={!idle} /> {c.status} ({fmt(c.count)})</label>
        {/each}
        <button class="btn" onclick={previewReset} disabled={!canPreviewReset}>
          {#if reading === 'preview' && !loadPv}<span class="spin"></span>Leyendo…{:else}Vista previa{/if}
        </button>
      </div>
      {#if !allStatuses && statuses.length === 0}<p class="hint">Marque «Todos» o al menos un estado.</p>{/if}
      {#if resetPv}
        <div class="pv" class:lit={!result}>
          <p class="sum">{count(resetPv.total, 'lead se reseteará', 'leads se resetearán')}:
            {#each resetPv.counts ?? [] as c, i (c.status)}{i ? ' · ' : ' '}{c.status} {fmt(c.count)}{/each}</p>
        </div>
      {/if}
    </section>

    {#if applying}
      <section class="step">
        <h2 class="step-head">Aplicando <span class="aside" role="status">{done === null ? 'Conectando…' : `${fmt(done)} de ${fmt(valid)}`}</span></h2>
        <progress class="progress" max={loadPv ? valid : 1} value={loadPv ? (done ?? 0) : 0} aria-label="Avance"></progress>
      </section>
    {/if}

    {#if result}
      <section class="step">
        <h2 class="step-head">Resultado · folio {result.r.folio}
          <span class="stamp" class:bad={failed.length > 0} style:--r="-2deg">{failed.length ? 'Con fallas' : 'Aplicado'}</span></h2>
        {#if result.kind === 'reset' && failed.length}
          <p class="why">El reseteo falló: {failed[0].error}</p>
        {:else}
        <p class="sum">{count(result.r.done, result.kind === 'load' ? 'cargado' : 'reseteado', result.kind === 'load' ? 'cargados' : 'reseteados')}
          {#if result.kind === 'load'} · {count(result.r.already, 'ya estaba en la lista', 'ya estaban en la lista')}{/if}
          · <span class:bad={failed.length > 0}>{count(failed.length, 'fallido', 'fallidos')}</span></p>
        {/if}
        {#if failed.length && result.kind === 'load'}
          <p class="why">Algunas filas no se aplicaron: revise el detalle y vuelva a generar la vista previa.</p>
          <table class="lines">
            <thead><tr><th>Línea</th><th>Teléfono</th><th>Error</th></tr></thead>
            <tbody>
              {#each failed as f, i (i)}
                <tr class="bad"><td>{f.line || ''}</td><td>{f.phone}</td><td><span class="stamp mini bad" style:--r={tilts[i % 3]}>Falló</span> <span class="why">{f.error}</span></td></tr>
              {/each}
            </tbody>
          </table>
        {/if}
      </section>
    {/if}

    <section class="step">
      <h2 class="step-head"><span class="disc">3</span>Marcación
        <span class="aside">Hopper: {fmt(sum.hopper)}</span></h2>
      <div class="row">
        <button class="btn" class:confirm={confirmStart} onclick={startDialer} disabled={!idle}>
          {#if reading === 'start'}<span class="spin"></span>Leyendo el hopper…{:else if confirmStart}Confirmar: marcar {count(sum.hopper, 'número', 'números')}{:else}Arrancar{/if}
        </button>
        <button class="btn danger" onclick={stopDialer} disabled={stopping || !app.active}>{#if stopping}<span class="spin"></span>Deteniendo…{:else}Detener{/if}</button>
        <button class="btn" onclick={loadHopper} disabled={!idle}>
          {#if reading === 'hopper'}<span class="spin"></span>Leyendo…{:else}Ver hopper{/if}
        </button>
      </div>
      {#if confirmStart}<p class="warn"><Icon name="alert" size={18} />Va a marcar {count(sum.hopper, 'número', 'números')} ahora (hopper) por {pbxName}. Presione de nuevo para confirmar.</p>{/if}
      {#if hopper}
        {#if hopper.length === 0}
          <p class="hint">El hopper está vacío.</p>
        {:else}
          <table class="lines">
            <thead><tr><th>Orden</th><th>Lead</th><th>Prioridad</th><th>Teléfono</th><th>Estado</th></tr></thead>
            <tbody>{#each hopper as h (h.order)}<tr><td>{h.order}</td><td>{h.leadId}</td><td>{h.priority}</td><td>{h.phone}</td><td>{h.status}</td></tr>{/each}</tbody>
          </table>
        {/if}
      {/if}
    </section>
  {/if}

  <div class="actions">
    <button class="btn primary" onclick={apply} disabled={!canApply}>
      {#if applying}<span class="spin"></span>Aplicando…{:else}Aplicar {loadPv ? `carga (${count(valid, 'lead', 'leads')})` : resetPv ? `reseteo (${count(resetPv.total, 'lead', 'leads')})` : ''}{/if}
    </button>
    {#if loadPv || resetPv || result}
      <button class="btn" onclick={discard} disabled={!idle}>{result ? 'Nueva operación' : 'Descartar'}</button>
    {/if}
    <span class="note" role="status">{note || waiting}</span>
  </div>
</div>

<style>
  .page { padding: 22px 28px 0; }
  .page > .step, .page > .notice { margin-bottom: 14px; }
  .row { display: flex; flex-wrap: wrap; align-items: end; gap: 8px; }
  .row .control { flex: 1; }
  .retry { margin-bottom: 14px; }
  .cols { margin-top: 10px; }
  .cols .field { flex: 1; min-width: 200px; }
  .facts { display: flex; flex-wrap: wrap; align-items: center; gap: 8px 22px; }
  .statuses { margin-top: 10px; display: flex; flex-wrap: wrap; gap: 6px 14px; }
  .chip b { color: var(--ink); }
  .toggles { display: flex; flex-wrap: wrap; align-items: center; gap: 8px 22px; }
  .toggles .btn { margin-left: auto; }
  .pv { margin-top: 12px; padding: 10px 14px; border: 2px solid var(--rule); border-radius: 10px; }
  .pv.lit { border-color: var(--ink); background: var(--lit-soft); }
  .sum { font-weight: 700; font-size: 14px; }
  .sum .bad, .why { color: var(--fail); }
  .why { font-size: 14px; text-wrap: pretty; }
  .progress { width: 100%; height: 8px; border: 0; appearance: none; background: var(--rule); }
  .progress::-webkit-progress-bar { background: var(--rule); }
  .progress::-webkit-progress-value { background: var(--sign); }
  .lines { width: 100%; margin-top: 10px; border-collapse: collapse; }
  .lines th, .lines td { padding: 7px 12px; border-bottom: 1px solid var(--rule); text-align: left; overflow-wrap: anywhere; }
  .lines th { color: var(--mute); font: 700 13px/1 var(--f); letter-spacing: 0.06em; text-transform: uppercase; }
  .lines tr.bad td { background: var(--fail-soft); }
  .lines.sample td { color: var(--mute); font-size: 13px; }
  .btn.confirm { border-color: var(--fail); color: var(--fail); }
  .warn { display: flex; align-items: center; gap: 6px; margin-top: 10px; color: var(--fail); font-weight: 700; }
</style>
