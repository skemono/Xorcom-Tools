<script lang="ts">
  import { onDestroy, untrack } from 'svelte'
  import { Events } from '@wailsio/runtime'
  import { ViciLinkService } from '../../bindings/github.com/skemono/Xorcom-Tools'
  import type { LinkPreview, LinkResult, LinkView } from '../../bindings/github.com/skemono/Xorcom-Tools'
  import type { LinkConfig, LinkStep } from '../../bindings/github.com/skemono/Xorcom-Tools/pbx'
  import Icon from '../Icon.svelte'
  import { app, errText, notify, talk } from '../state.svelte'

  const USE_QUITAR = 'En una PBX enlazada no se cambia: use Quitar y luego enlace de nuevo.'

  let view = $state<LinkView | null>(null)
  let viewError = $state('')
  let cfg = $state<LinkConfig | null>(null)
  let viciID = $state('')
  let testNumber = $state('')
  let mode = $state<'install' | 'remove'>('install')
  let preview = $state<LinkPreview | null>(null)
  let result = $state<LinkResult | null>(null)
  let note = $state('')
  let applying = $state(false)
  let done = $state(0)
  let reading = $state<'' | 'state' | 'preview' | 'pending' | 'peers'>('')
  let confirmRemove = $state(false)
  let confirmReload = $state(false)
  let confirmTimer: ReturnType<typeof setTimeout> | undefined
  let removeTimer: ReturnType<typeof setTimeout> | undefined
  let reloading = $state(false)
  let portalMsg = $state('')
  let otherPending = $state<boolean | null>(null)
  let pendingNote = $state('')
  let peers = $state<LinkStep[] | null>(null)
  let portalOk = $state(false)
  let linesEdited = $state(false) // once the user types the remote agent lines, they stop following the members
  const idle = $derived(!app.busy && !reading)

  const pbxName = $derived(app.profiles.find((p) => p.profile.id === app.active)?.profile.name ?? 'la PBX')
  const viciName = $derived(view?.vicis?.find((v) => v.id === viciID)?.name ?? 'el ViciDial')
  const linked = $derived(!!view?.linked)
  const ps = $derived(view?.pbx)
  const classes = $derived(ps?.classes ?? [])
  const queues = $derived(ps?.queues ?? [])
  const extensions = $derived(ps?.extensions ?? [])
  const sounds = $derived(view?.vici?.sounds ?? [])
  const callTimes = $derived(view?.vici?.callTimes ?? [])
  const ready = $derived(!!view && !!viciID && !!cfg)
  const canQuitar = $derived(!!view && (view.linked || !!view.savedVici))
  const qlock = $derived(cfg?.dest === 'queue' && !!view?.queueAnswers)

  const stateText = $derived(!view ? '' : view.distinct ? 'Distinto: el carrier fue editado a mano'
    : view.linked ? `Enlazada (sitio ${view.site})` : 'No enlazada')
  const steps = $derived<LinkStep[]>((result?.steps ?? preview?.plan.steps) ?? [])
  const canApply = $derived(!!preview && !result && preview.blocked === 0 && preview.new > 0 && idle)
  const cfgReason = $derived(
    !cfg ? '' : !cfg.site ? 'Falta el código de sitio.'
    : !cfg.cosId ? 'Elija la clase de servicio del trunk.'
    : !cfg.pbxVoiceIp ? 'Escriba la IP de voz de la PBX.'
    : !cfg.viciVoiceIp ? 'Escriba la IP de voz del ViciDial.'
    : cfg.dest === 'queue' && !cfg.queue ? 'Elija la cola.'
    : cfg.dest === 'ringgroup' && !cfg.members?.length ? 'Elija al menos una extensión para el grupo de timbrado.'
    : !/^\d{3,20}$/.test(testNumber) ? 'Escriba un número de prueba para revisar la ruta de salida.' : '',
  )
  const canPreview = $derived(mode === 'remove' ? canQuitar : ready && !cfgReason && !view?.noSite)
  const waiting = $derived(
    reading === 'state' ? 'Leyendo las dos cajas…' : reading === 'preview' ? 'Preparando la vista previa…' : result ? ''
      : !app.active ? 'Elija una PBX en el encabezado.' : !(view?.vicis?.length) ? ''
      : !viciID ? 'Elija el servidor ViciDial.'
      : mode === 'install' && view?.noSite && !linked ? view.noSite
      : !canPreview ? (mode === 'remove' ? 'Esta PBX no está enlazada.' : cfgReason)
      : !preview ? 'Genere la vista previa.'
      : preview.blocked > 0 ? 'Hay pasos bloqueados: resuélvalos antes de aplicar.'
      : preview.new === 0 ? 'No hay cambios: todo ya está así.' : '',
  )
  // Also once a link reads complete with nothing left to apply: an earlier Aplicar with a failure may have saved
  // trunk and ring group in the portal without the reload that puts them to work (lab, folio 15).
  const needsReload = $derived(
    (!!result && !result.failed && !!result.steps?.some((s) => s.status === 'aplicado' && s.box === 'pbx')) ||
      (!result && !!preview && !preview.plan.remove && preview.new === 0 && preview.blocked === 0),
  )

  // The remote agent lines follow the destination's member count until the user edits them.
  function syncLines() {
    if (!cfg || linesEdited) return
    const n = cfg.dest === 'queue' ? (queues.find((q) => q.extension === cfg?.queue)?.members ?? 0) : (cfg.members?.length ?? 0)
    cfg.lines = Math.min(50, Math.max(1, n))
  }

  // Only the newest read may land: a PBX switch mid-read must not show the old PBX.
  let seq = 0
  onDestroy(() => seq++)
  async function load(id: string, manual = false) {
    const mine = ++seq
    discard()
    viewError = ''
    if (!app.active) {
      view = null
      cfg = null
      reading = ''
      return
    }
    reading = 'state'
    try {
      const v = await talk(ViciLinkService.State(id))
      if (mine !== seq) return
      view = v
      viciID = v.viciID
      cfg = v.viciID ? { ...v.config, members: [...(v.config.members ?? [])] } : null
      linesEdited = v.linked
      syncLines()
      if (manual) notify('ok', 'Estado leído de las dos cajas.')
    } catch (e) {
      if (mine !== seq) return
      viewError = errText(e)
      viciID = id // the old Vici must not stay active behind a failed read
      cfg = null
      notify('fail', `No se pudo leer el estado: ${errText(e)}`, 10000)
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
      view = null
      cfg = null
      mode = 'install'
      untrack(() => load(''))
    }
  })

  async function runPreview() {
    if (!canPreview) return
    const mine = seq
    reading = 'preview'
    note = ''
    preview = null
    result = null
    try {
      preview = await talk(mode === 'install' && cfg
        ? ViciLinkService.PreviewInstall({ ...cfg, viciId: viciID }, testNumber.trim())
        : ViciLinkService.PreviewRemove())
      if (mine !== seq) { preview = null; return }
      if (preview.blocked) notify('fail', 'Hay pasos bloqueados en la vista previa: revise las líneas en rojo.', 10000)
      if (mode === 'remove' && !preview.plan.steps?.length) { // the Go side already dropped the saved link
        notify('info', 'No quedaba nada instalado: se borró el enlace guardado.')
        void refresh()
      }
    } catch (e) {
      if (mine !== seq) return
      note = errText(e)
      notify('fail', `No se pudo preparar la vista previa: ${errText(e)}`, 10000)
    } finally {
      if (mine === seq) reading = ''
    }
  }

  // Re-reads the boxes after a run without dropping the result on screen.
  async function refresh() {
    const mine = seq
    try {
      const v = await talk(ViciLinkService.State(viciID))
      if (mine !== seq) return
      view = v
      cfg = { ...v.config, members: [...(v.config.members ?? [])] }
    } catch { /* the result stays; Actualizar re-reads */ }
  }

  async function apply() {
    if (!canApply) return
    if (mode === 'remove' && !confirmRemove) { // two-step: the second click of a double-click never confirms
      confirmRemove = true
      clearTimeout(removeTimer)
      removeTimer = setTimeout(() => (confirmRemove = false), 10000)
      return
    }
    confirmRemove = false
    clearTimeout(removeTimer)
    app.busy = true
    applying = true
    done = 0
    note = ''
    const off = Events.On('vicienlace:avance', (e) => (done = e.data as number))
    try {
      result = await talk(ViciLinkService.Apply())
      if (result.failed) notify('fail', `Folio ${result.folio}: ${result.failed} paso(s) fallaron. Revise las líneas en rojo.`)
      else notify('ok', `Folio ${result.folio}: ${result.applied} paso(s) aplicados.`)
    } catch (e) {
      preview = null // the Go side claims the preview once: a refused attempt needs a fresh one
      note = errText(e)
      notify('fail', `No se pudo aplicar: ${errText(e)}`)
    } finally {
      off()
      applying = false
      app.busy = false
    }
    if (result) await refresh()
  }

  function discard() {
    preview = null
    result = null
    note = ''
    portalMsg = ''
    portalOk = false
    peers = null
    confirmReload = false
    confirmRemove = false
    clearTimeout(confirmTimer)
    clearTimeout(removeTimer)
    otherPending = null
    pendingNote = ''
  }

  function setMode(m: 'install' | 'remove') {
    mode = m
    discard()
  }

  const toggleMember = (n: string, on: boolean) => {
    if (cfg) cfg.members = on ? [...(cfg.members ?? []), n] : (cfg.members ?? []).filter((x) => x !== n)
    syncLines()
    discard()
  }

  // Same two-step portal Apply as F-02/F-03 (it reloads the whole PBX with every pending portal change).
  async function reloadPBX() {
    if (!confirmReload) {
      const mine = seq
      reading = 'pending'
      pendingNote = ''
      try {
        const p = await talk(ViciLinkService.PendingPortalChanges())
        if (mine !== seq) return
        otherPending = p
      } catch (e) {
        if (mine !== seq) return
        otherPending = null
        pendingNote = `No se pudo verificar si hay otros cambios pendientes: ${errText(e)}`
      } finally {
        if (mine === seq) reading = ''
      }
      confirmReload = true
      clearTimeout(confirmTimer)
      confirmTimer = setTimeout(() => (confirmReload = false), 8000)
      return
    }
    confirmReload = false
    clearTimeout(confirmTimer)
    app.busy = true
    reloading = true
    portalMsg = ''
    portalOk = false
    try {
      portalMsg = await talk(ViciLinkService.ApplyPortal())
      portalOk = true
      notify('ok', `PBX recargada: ${portalMsg}`)
    } catch (e) {
      portalMsg = errText(e)
      notify('fail', `No se pudo recargar la PBX: ${errText(e)}`)
    } finally {
      reloading = false
      app.busy = false
    }
  }

  async function checkPeers() {
    const mine = seq
    reading = 'peers'
    peers = null
    try {
      const p = (await talk(ViciLinkService.CheckPeers())) ?? []
      if (mine === seq) peers = p
    } catch (e) {
      if (mine === seq) notify('fail', `No se pudo comprobar el enlace: ${errText(e)}`, 10000)
    } finally {
      if (mine === seq) reading = ''
    }
  }

  const failedRow = (s: LinkStep) => s.status === 'bloqueado' || s.status === 'fallo'
  const planned = (s: LinkStep) => (s.status === 'bloqueado' ? `Bloqueado: ${s.error}` : s.after) // an omitir step's After says why
  const warnings = $derived([...(result?.warnings ?? []), ...(!result ? (preview?.plan.warnings ?? []) : [])])
  const tilts = ['-3deg', '-1.5deg', '-4.5deg']
</script>

<div class="page">
  <h1>Enlace ViciDial</h1>
  <p class="lead">Enlaza esta PBX con un ViciDial: carrier, campaña, remote agent y destino de las transferencias. Nada se escribe hasta Aplicar.</p>

  {#if viewError}
    <p class="notice"><Icon name="alert" /><span>{viewError}</span></p>
  {:else if !app.active}
    <p class="hint">Elija una PBX en el encabezado.</p>
  {:else if view && !(view.vicis?.length)}
    <p class="notice"><Icon name="alert" />Agregue un servidor ViciDial en Conexiones (F-01).</p>
  {/if}

  {#if !view && viewError}
    <button class="btn" onclick={() => load(viciID, true)} disabled={!idle || !app.active}>
      {#if reading === 'state'}<span class="spin"></span>Leyendo…{:else}<Icon name="refresh" size={18} />Actualizar{/if}
    </button>
  {/if}

  {#if view && view.vicis?.length}
    <section class="step">
      <h2 class="step-head"><span class="disc">1</span>Estado{#if reading === 'state'}<span class="aside doing"><span class="spin"></span>Leyendo las dos cajas…</span>{/if}</h2>
      <dl class="state">
        <dt>PBX · {pbxName}</dt><dd>{viciID ? stateText : 'Elija el servidor ViciDial'}</dd>
        <dt>ViciDial · {viciID ? viciName : 'sin elegir'}</dt><dd>{viciID ? stateText : '—'}</dd>
      </dl>
      {#if view.distinct}<p class="why">El carrier no se pudo leer: fue editado a mano. Quite el enlace antes de volver a enlazar.</p>{/if}
      <button class="btn" onclick={() => load(viciID, true)} disabled={!idle || !app.active} title="Volver a leer el estado de las dos cajas">
        {#if reading === 'state'}<span class="spin"></span>Leyendo…{:else}<Icon name="refresh" size={18} />Actualizar{/if}
      </button>
    </section>

    <section class="step">
      <h2 class="step-head"><span class="disc">2</span>Ajustes</h2>
      <div class="row">
        <label class="check"><input type="radio" name="vl-mode" checked={mode === 'install'} onchange={() => setMode('install')} disabled={!idle} /> Enlazar o cambiar ajustes</label>
        <label class="check" title={canQuitar ? '' : 'Esta PBX no está enlazada'}><input type="radio" name="vl-mode" checked={mode === 'remove'} onchange={() => setMode('remove')} disabled={!idle || !canQuitar} /> Quitar</label>
      </div>
      {#if !canQuitar}<p class="hint">«Quitar» está desactivado: esta PBX no está enlazada.</p>{/if}

      {#if mode === 'remove'}
        <p class="hint">Quitar borra el carrier, la campaña, el remote agent y lo de la Xorcom; la lista y sus leads quedan. La campaña debe estar detenida (F-05).</p>
      {:else}
        <div class="settings" onchange={discard} role="group" aria-label="Ajustes">
          <label for="vl-vici">Servidor ViciDial</label>
          <div>
            <select id="vl-vici" class="control" value={viciID} onchange={(e) => load(e.currentTarget.value)} disabled={!idle || linked}>
              <option value="">Elija uno…</option>
              {#each view.vicis ?? [] as v (v.id)}<option value={v.id}>{v.name}</option>{/each}
            </select>
            {#if linked}<p class="hint">{USE_QUITAR}</p>{/if}
          </div>

          {#if cfg}
            <label for="vl-site">Código de sitio</label>
            <div>
              <input id="vl-site" class="control mono" bind:value={cfg.site} disabled={!idle || linked} inputmode="numeric" maxlength="2" spellcheck="false" />
              {#if linked}<p class="hint">{USE_QUITAR}</p>{:else if view.noSite}<p class="why">{view.noSite}</p>{:else}<p class="hint">Dos dígitos, de 10 a 99; se propone el siguiente libre.</p>{/if}
            </div>

            <label for="vl-pip">IP de voz de la PBX</label>
            <div>
              <input id="vl-pip" class="control mono" bind:value={cfg.pbxVoiceIp} disabled={!idle || linked} spellcheck="false" />
              <p class="hint">{linked ? USE_QUITAR : cfg.pbxVoiceIp ? 'Propuesta por la herramienta: confírmela o corríjala.' : 'No se pudo proponer: escríbala.'}</p>
            </div>
            <label for="vl-vip">IP de voz del ViciDial</label>
            <div>
              <input id="vl-vip" class="control mono" bind:value={cfg.viciVoiceIp} disabled={!idle || linked} spellcheck="false" />
              <p class="hint">{linked ? USE_QUITAR : cfg.viciVoiceIp ? 'Propuesta por la herramienta: confírmela o corríjala.' : 'No se pudo proponer: escríbala.'}</p>
            </div>

            <label for="vl-dest">Destino</label>
            <div>
              <select id="vl-dest" class="control" bind:value={cfg.dest} onchange={(e) => { if (cfg && e.currentTarget.value === 'queue' && view?.queueAnswers) cfg.noAnswer = false; syncLines() }} disabled={!idle || linked}>
                <option value="ringgroup">Grupo de timbrado nuevo{view.destAuto === 'ringgroup' ? ' (automático)' : ''}</option>
                <option value="queue" disabled={!ps?.hasCC}>Cola existente{view.destAuto === 'queue' ? ' (automático)' : ''}</option>
              </select>
              {#if linked}<p class="hint">{USE_QUITAR}</p>{:else if !ps?.hasCC}<p class="hint">Cola no disponible: esta PBX no tiene Call Center.</p>{/if}
            </div>

            {#if cfg.dest === 'queue'}
              <label for="vl-queue">Cola</label>
              <div>
                <select id="vl-queue" class="control" bind:value={cfg.queue} onchange={syncLines} disabled={!idle}>
                  <option value="">Elija una…</option>
                  {#each queues as q (q.id)}<option value={q.extension}>Nº {q.extension} · {q.description}</option>{/each}
                </select>
                <p class="hint">Solo se referencia: la cola no se edita.</p>
              </div>
            {:else}
              <label for="vl-rg">Número del grupo de timbrado</label>
              <input id="vl-rg" class="control mono" bind:value={cfg.ringGroup} disabled={!idle} inputmode="numeric" spellcheck="false" />
              <span id="vl-members">Miembros</span>
              <div class="members" role="group" aria-labelledby="vl-members">
                {#each extensions as x (x.id)}
                  <label class="check"><input type="checkbox" checked={cfg.members?.includes(x.number)} onchange={(e) => toggleMember(x.number, e.currentTarget.checked)} disabled={!idle} />{x.number} · {x.name}</label>
                {:else}
                  <span class="hint">La PBX no tiene extensiones.</span>
                {/each}
              </div>
            {/if}

            <label for="vl-ring">Segundos de timbre</label>
            <input id="vl-ring" class="control" type="number" min="10" max="120" bind:value={cfg.ringTime} disabled={!idle} />

            <span id="vl-moh">Mientras timbra</span>
            <div role="radiogroup" aria-labelledby="vl-moh">
              <label class="check"><input type="radio" name="vl-moh" checked={!cfg.moh} onchange={() => { if (cfg) cfg.moh = false }} disabled={!idle} /> Tono de timbre</label>
              <label class="check"><input type="radio" name="vl-moh" checked={cfg.moh} onchange={() => { if (cfg) cfg.moh = true }} disabled={!idle || cfg.noAnswer} /> Música</label>
              {#if cfg.noAnswer}<p class="hint">«Música» no se puede usar con «Si nadie contesta» activo: apague esa opción para elegirla.</p>{/if}
            </div>

            <span id="vl-na">Si nadie contesta</span>
            <label class="check" for="vl-na-c"><input id="vl-na-c" type="checkbox" bind:checked={cfg.noAnswer} onchange={() => { if (cfg?.noAnswer) cfg.moh = false }} disabled={!idle || qlock} /> Reproducir el audio y marcar el lead SINAG (se vuelve a intentar)</label>
            {#if qlock}<p class="hint">Desactivado: la cola contesta al entrar; el Vici no puede saber si nadie contestó.</p>{/if}

            <label for="vl-audio">Audio «le llamaremos»</label>
            <div>
              <select id="vl-audio" class="control" bind:value={cfg.audio} disabled={!idle || !cfg.noAnswer}>
                <option value="">Ninguno (solo cuelga)</option>
                {#each sounds as s (s)}<option value={s}>{s}</option>{/each}
              </select>
              {#if !cfg.noAnswer}<p class="hint">Necesita «Si nadie contesta» activo.</p>{/if}
            </div>

            <label for="vl-rdelay">Minutos para reintentar</label>
            <div>
              <input id="vl-rdelay" class="control" type="number" min="2" max="719" value={Math.round(cfg.recycleDelay / 60)} oninput={(e) => { if (cfg) cfg.recycleDelay = Math.round(e.currentTarget.valueAsNumber * 60) || 0 }} disabled={!idle || !cfg.noAnswer} />
              {#if !cfg.noAnswer}<p class="hint">Necesita «Si nadie contesta» activo.</p>{/if}
            </div>
            <label for="vl-rmax">Máximo de reintentos</label>
            <div>
              <input id="vl-rmax" class="control" type="number" min="1" max="10" bind:value={cfg.recycleMax} disabled={!idle || !cfg.noAnswer} />
              {#if !cfg.noAnswer}<p class="hint">Necesita «Si nadie contesta» activo.</p>{/if}
            </div>

            <span id="vl-an">Nombre que ve el agente</span>
            <label class="check" for="vl-an-c"><input id="vl-an-c" type="checkbox" bind:checked={cfg.agentName} disabled={!idle} /> «Cliente &lt;número&gt;» (solo en la pata del agente)</label>

            <span id="vl-rec">Grabación</span>
            <label class="check" for="vl-rec-c"><input id="vl-rec-c" type="checkbox" bind:checked={cfg.record} disabled={!idle} /> Grabar todas las llamadas en el Vici</label>

            <label for="vl-lines">Líneas del remote agent</label>
            <input id="vl-lines" class="control" type="number" min="1" max="50" bind:value={cfg.lines} oninput={() => (linesEdited = true)} disabled={!idle} />

            <label for="vl-time">Horario de la campaña</label>
            <select id="vl-time" class="control" bind:value={cfg.callTime} disabled={!idle}>
              {#each callTimes.includes(cfg.callTime) ? callTimes : [cfg.callTime, ...callTimes] as t (t)}<option value={t}>{t}</option>{/each}
            </select>

            <label for="vl-prefix">Prefijo de salida en la Xorcom</label>
            <input id="vl-prefix" class="control mono" bind:value={cfg.prefix} disabled={!idle} inputmode="numeric" maxlength="4" spellcheck="false" />

            <label for="vl-cos">Clase de servicio del trunk</label>
            <div>
              <select id="vl-cos" class="control" bind:value={cfg.cosId} disabled={!idle}>
                <option value={0}>Elija una…</option>
                {#each classes as c (c.id)}<option value={c.id}>{c.name}{c.description ? ` · ${c.description}` : ''}</option>{/each}
              </select>
              <p class="hint">Debe llegar a las rutas de salida.</p>
            </div>

            <span id="vl-f2b">Whitelist fail2ban</span>
            <label class="check" for="vl-f2b-c"><input id="vl-f2b-c" type="checkbox" bind:checked={cfg.fail2ban} disabled={!idle} /> Agregar la IP del Vici en Intrusion Detection</label>

            <span id="vl-fw">Whitelist firewall</span>
            <div>
              <label class="check" for="vl-fw-c"><input id="vl-fw-c" type="checkbox" bind:checked={cfg.firewall} disabled={!idle || !ps?.firewallOn} /> Agregar la IP del Vici al firewall de la Xorcom</label>
              {#if !ps?.firewallOn}<p class="hint">El firewall de la Xorcom está apagado.</p>{/if}
            </div>

            {#if view.ntpOffered}
              <span id="vl-ntp">Hora desde el Vici (NTP)</span>
              <label class="check" for="vl-ntp-c"><input id="vl-ntp-c" type="checkbox" bind:checked={cfg.ntp} disabled={!idle} /> La Xorcom no tiene fuente de hora: tomarla del Vici</label>
            {/if}

            <label for="vl-test">Número de prueba</label>
            <div>
              <input id="vl-test" class="control mono" bind:value={testNumber} disabled={!idle} inputmode="numeric" spellcheck="false" />
              <p class="hint">Un número externo real: solo se revisa que una ruta de salida lo acepte; no se llama. La llamada de prueba se hace a mano desde F-05.</p>
            </div>
          {/if}
        </div>
      {/if}
    </section>

    {#if preview}
      <section class="review" class:lit={!result}>
        <div class="bar">
          {#if result}
            <span class="disc done"><Icon name="check" size={16} /></span>
            <h2 class="bar-title">Resultado</h2>
            <span class="stamp" class:bad={result.failed > 0} style:--r="-2deg">{result.failed ? 'Con fallas' : 'Aplicado'}</span>
            <span class="sum">Folio {result.folio} · {result.applied} aplicado(s) · {result.skipped} omitido(s) · <span class:bad={result.failed > 0}>{result.failed} fallido(s)</span>{#if result.notRun} · {result.notRun} sin ejecutar{/if}</span>
          {:else if applying}
            <span class="disc">4</span>
            <h2 class="bar-title">Aplicando</h2>
            <span class="sum" role="status">{done} de {steps.length} pasos</span>
            <progress class="progress" max={steps.length} value={done} aria-label="Avance"></progress>
          {:else}
            <span class="disc">3</span>
            <h2 class="bar-title">Vista previa</h2>
            <Icon name="arrow-right" />
            <span class="sum">{preview.new} nuevo(s) · {preview.skip} sin cambio · <span class:bad={preview.blocked > 0}>{preview.blocked} bloqueado(s)</span></span>
          {/if}
        </div>
        {#if preview.route}<p class="route">Ruta de salida: «{preview.route}»</p>{/if}
        {#each warnings as w}<p class="warnline"><Icon name="alert" size={18} /><span>{w}</span></p>{/each}
        {#if steps.length}
          <table class="lines">
            <colgroup><col class="c-num" /><col class="c-state" /><col /><col class="c-cur" /><col class="c-res" /></colgroup>
            <thead>
              <tr>
                <th class="num">Nº</th>
                <th><span class="sr">Estado</span></th>
                <th>Paso</th>
                <th>Actual</th>
                <th>{result ? 'Resultado' : 'Nuevo'}</th>
              </tr>
            </thead>
            <tbody>
              {#each steps as s, i (i)}
                <tr class:bad={failedRow(s)}>
                  <td class="num">{String(i + 1).padStart(2, '0')}</td>
                  <td><span class="mark" class:ok={s.status === 'aplicado'} class:bad={failedRow(s)} class:skip={s.status === 'omitir' || s.status === 'omitido' || s.status === 'no_ejecutado'}></span></td>
                  <td>{s.label} <span class="tag">{s.box === 'vici' ? 'Vici' : 'PBX'}</span></td>
                  <td class="quiet">{s.before}</td>
                  <td>
                    {#if s.status === 'aplicado'}
                      <span class="stamp mini" style:--r={tilts[i % 3]}>Aplicado</span>
                    {:else if s.status === 'fallo'}
                      <span class="stamp mini bad" style:--r={tilts[i % 3]}>Falló</span> <span class="why">{s.error}</span>
                    {:else if s.status === 'omitido'}
                      <span class="stamp mini skip" style:--r={tilts[i % 3]}>Omitido</span> <span class="quiet">{s.error}</span>
                    {:else if s.status === 'no_ejecutado'}
                      <span class="quiet">No se ejecutó</span>
                    {:else if s.status === 'omitir'}
                      <span class="quiet">{planned(s)}</span>
                    {:else}
                      <span class:why={s.status === 'bloqueado'} class:new={s.status === 'nuevo'}>{planned(s)}</span>
                    {/if}
                  </td>
                </tr>
              {/each}
            </tbody>
          </table>
        {/if}
        {#if result?.failed}
          <p class="failcopy">Algo falló y no se deshizo nada. Revise las líneas en rojo; un segundo Aplicar continúa desde donde quedó.</p>
        {/if}
        {#if preview.plan.dialplan && !result}
          <details class="file">
            <summary>Dialplan del carrier que se instalará</summary>
            <pre class="sample">{preview.plan.dialplan}</pre>
          </details>
        {/if}
      </section>

      {#if needsReload}
        <section class="step reload">
          <h2 class="step-head"><span class="disc">5</span>Aplicar cambios en la PBX{#if portalOk && !reloading}<span class="ok"><Icon name="check" /></span>{/if}</h2>
          <p class="reload-why">Para asegurar que la PBX use los cambios, aplíquelos. Esto recarga la PBX y aplica también cualquier otro cambio pendiente del portal.</p>
          <div class="reload-row">
            <button class="btn" class:confirm={confirmReload} onclick={(e) => e.detail <= 1 && reloadPBX()} disabled={!idle}>
              {#if reading === 'pending'}<span class="spin"></span>Verificando cambios pendientes…{:else if reloading}<span class="spin"></span>Recargando la PBX…{:else}<Icon name="reload" size={18} />{confirmReload ? 'Confirmar: recargar la PBX' : 'Aplicar cambios en la PBX'}{/if}
            </button>
            {#if confirmReload && otherPending}
              <span class="warn"><Icon name="alert" size={18} />Hay otros cambios pendientes en el portal; también se aplicarán.</span>
            {:else if confirmReload && otherPending === false}
              <span class="tag">No hay otros cambios pendientes en el portal.</span>
            {:else if confirmReload && pendingNote}
              <span class="tag">{pendingNote}</span>
            {/if}
          </div>
          {#if portalMsg}<p class="portal-msg">{portalMsg}</p>{/if}
          {#if portalOk && !preview?.plan.remove}
            <div class="reload-row peers">
              <button class="btn" onclick={checkPeers} disabled={!idle}>
                {#if reading === 'peers'}<span class="spin"></span>Comprobando (hasta 90 s)…{:else}<Icon name="link" size={18} />Comprobar enlace{/if}
              </button>
            </div>
            {#if peers}
              <ul class="peerlist">
                {#each peers as s, i (i)}
                  <li class:bad={s.status === 'fallo'}>
                    <span class="stamp mini" class:bad={s.status === 'fallo'} style:--r={tilts[i % 3]}>{s.status === 'fallo' ? 'Falló' : 'Aplicado'}</span>
                    {s.label}: {s.after || 'sin respuesta'}{#if s.error} <span class="why">{s.error}</span>{/if}
                  </li>
                {/each}
              </ul>
            {/if}
          {/if}
        </section>
      {/if}
    {/if}
  {/if}

  <div class="actions">
    <button class="btn primary" class:confirm={confirmRemove} onclick={(e) => e.detail <= 1 && apply()} disabled={!canApply}>
      {#if applying}<span class="spin"></span>Aplicando… {done} de {steps.length}{:else}<span class="disc">4</span>{mode === 'remove' ? (confirmRemove ? 'Confirmar: quitar' : 'Quitar') : 'Aplicar'}{/if}
    </button>
    <button class="btn" onclick={runPreview} disabled={!idle || !canPreview}>
      {#if reading === 'preview'}<span class="spin"></span>Leyendo…{:else}Vista previa{/if}
    </button>
    {#if preview || result}
      <button class="btn" onclick={() => { discard(); if (!canQuitar) mode = 'install' }} disabled={!idle}>{result ? 'Nueva carga' : 'Descartar'}</button>
    {/if}
    <span class="note" role="status">
      {#if confirmRemove}Quitar el enlace de {pbxName} con {viciName}: se borran el carrier, la campaña, el remote agent y lo de la Xorcom; la lista y sus leads quedan. Pulse otra vez para confirmar.{:else}{note || waiting}{/if}
    </span>
  </div>
</div>

<style>
  .page { padding: 22px 28px 0; }
  .notice { margin-bottom: 14px; }
  .step { margin-top: 14px; }
  .ok { display: inline-flex; color: var(--ok); }
  .row { display: flex; gap: 22px; margin-bottom: 12px; }
  .state { display: grid; grid-template-columns: max-content 1fr; gap: 4px 18px; margin: 0 0 12px; }
  .state dt { color: var(--mute); }
  .state dd { margin: 0; font-weight: 700; }
  .settings { display: grid; grid-template-columns: minmax(200px, max-content) minmax(0, 420px); gap: 10px 18px; align-items: start; }
  .settings > label:not(.check), .settings > span { padding-top: 8px; }
  .settings .hint { margin-top: 4px; }
  .members { display: grid; gap: 6px; max-height: 180px; overflow-y: auto; padding: 4px 2px; }

  .review { margin-top: 14px; border: 2px solid var(--rule); border-radius: 12px; background: var(--panel); overflow: clip; }
  .review.lit { border-color: var(--ink); background: var(--lit-soft); }
  .bar {
    position: sticky; top: var(--head-h, 0px); z-index: 2;
    display: flex; align-items: center; gap: 12px;
    height: 54px; padding: 0 16px; border-bottom: 2px solid var(--rule); background: var(--panel);
  }
  .review.lit .bar { border-bottom-color: var(--ink); background: var(--lit); }
  .review.lit .bar .disc { background: var(--ink); color: var(--lit); }
  .bar-title { font: 800 16px/1.2 var(--f); white-space: nowrap; }
  .bar .stamp { padding: 3px 9px 2px; font-size: 13px; }
  .sum { margin-left: auto; font-weight: 700; font-size: 14px; white-space: nowrap; }
  .sum .bad { color: var(--fail); }
  .progress { position: absolute; left: 0; bottom: -2px; width: 100%; height: 5px; border: 0; appearance: none; background: transparent; }
  .progress::-webkit-progress-bar { background: transparent; }
  .progress::-webkit-progress-value { background: var(--sign); }
  .route { padding: 10px 16px; border-bottom: 1px solid var(--rule); font-weight: 700; }
  .review.lit .route { border-bottom-color: var(--lit-rule); }
  .warnline { display: flex; align-items: flex-start; gap: 8px; padding: 10px 16px; border-bottom: 1px solid var(--rule); font-weight: 700; }
  .review.lit .warnline { border-bottom-color: var(--lit-rule); }
  .failcopy { padding: 10px 16px; border-top: 1px solid var(--rule); background: var(--fail-soft); color: var(--fail); font-weight: 700; }

  /* Fixed layout: columns never reflow when stamps change a row. */
  .lines { width: 100%; table-layout: fixed; border-collapse: separate; border-spacing: 0; }
  .c-num { width: 60px; }
  .c-state { width: 40px; }
  .c-cur { width: 22%; }
  .c-res { width: 34%; }
  .lines th {
    position: sticky; top: calc(var(--head-h, 0px) + 54px); z-index: 1;
    padding: 9px 12px 8px 16px; border-bottom: 1px solid var(--rule); background: var(--panel);
    color: var(--mute); font: 700 13px/1 var(--f); letter-spacing: 0.06em; text-transform: uppercase; text-align: left;
  }
  .review.lit .lines th { border-bottom-color: var(--lit-rule); background: var(--lit-soft); }
  .lines td { padding: 9px 12px 9px 16px; border-bottom: 1px solid var(--rule); vertical-align: middle; overflow-wrap: anywhere; }
  .review.lit .lines td { border-bottom-color: var(--lit-rule); }
  .lines tbody tr:last-child td { border-bottom: 0; }
  .lines tr.bad td { background: var(--fail-soft); }
  .num { color: var(--mute); }
  .tag { color: var(--mute); font-size: 13px; }
  .new { font-weight: 700; }
  .why { color: var(--fail); font-size: 14px; text-wrap: pretty; }
  .quiet { color: var(--mute); }
  .review.lit :is(.num, .tag, .quiet), .review.lit .lines th { color: var(--lit-mute); }
  .lines tr.bad :is(.num, .tag, .quiet) { color: var(--ink); }
  .mark { display: block; width: 14px; height: 14px; border: 2px solid var(--rule-strong); border-radius: 50%; }
  .mark.ok { border-color: var(--ok); background: var(--ok); }
  .mark.bad { border-color: var(--fail); background: var(--fail); }
  .mark.skip { border-style: dashed; border-color: var(--mute); }
  .file { padding: 10px 16px; border-top: 1px solid var(--rule); }
  .file summary { cursor: pointer; font-weight: 700; }
  .sample { margin: 8px 0 0; padding: 8px 12px; border-radius: 8px; background: var(--panel); font: 400 13px/1.5 var(--f-mono); overflow-x: auto; }

  .reload-why { max-width: 72ch; margin-bottom: 12px; }
  .reload-row { display: flex; flex-wrap: wrap; align-items: center; gap: 12px; }
  .reload-row.peers { margin-top: 12px; }
  .btn.confirm { border-color: var(--fail); color: var(--fail); }
  .warn { display: inline-flex; align-items: center; gap: 6px; color: var(--fail); font-weight: 700; }
  .portal-msg { margin-top: 10px; color: var(--mute); }
  .stamp.skip { color: var(--mute); }
  .peerlist { list-style: none; margin: 10px 0 0; padding: 0; display: grid; gap: 8px; }
  .peerlist li.bad { color: var(--fail); }
</style>
