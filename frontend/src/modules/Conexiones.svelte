<script lang="ts">
  import { tick, untrack } from 'svelte'
  import { ProfileService } from '../../bindings/github.com/skemono/Xorcom-Tools'
  import type { ChannelResult, Profile, Secrets, ViciProfile, ViciSecrets } from '../../bindings/github.com/skemono/Xorcom-Tools/pbx'
  import Icon from '../Icon.svelte'
  import { app, reload, switchPBX, errText, notify, talk } from '../state.svelte'

  const blank = (): Profile => ({
    id: '', name: '', host: '', voiceIP: '', vici: '',
    api: { enabled: true, baseURL: '', user: 'admin', certSHA256: '' },
    ssh: { enabled: true, port: 22, user: 'root', keyPath: '', hostKeySHA256: '' },
    ami: { enabled: true, port: 5038, user: '' },
  })
  const noSecrets = (): Secrets => ({ api: '', ssh: '', sshKey: '', ami: '' })
  const blankVici = (): ViciProfile => ({
    id: '', name: '', host: '', voiceIP: '',
    web: { baseURL: '', user: '' },
    ssh: { enabled: true, port: 22, user: 'root', keyPath: '', hostKeySHA256: '' },
  })
  const noViciSecrets = (): ViciSecrets => ({ web: '', ssh: '', sshKey: '' })

  let form = $state<Profile>(blank())
  let secrets = $state<Secrets>(noSecrets())
  let results = $state<ChannelResult[]>([])
  let note = $state('')
  let confirmDelete = $state(false)
  // What this tool is doing right now (never locks navigation).
  let doing = $state<'' | 'saving' | 'testing' | 'trusting' | 'deleting'>('')
  const idle = $derived(!doing && !app.busy)
  const has = $derived(app.profiles.find((v) => v.profile.id === form.id)?.has)

  function edit(id: string) {
    const v = app.profiles.find((v) => v.profile.id === id)
    if (!v) return
    form = $state.snapshot(v.profile)
    secrets = noSecrets()
    results = []
    note = ''
    confirmDelete = false
  }

  function fresh() {
    form = blank()
    secrets = noSecrets()
    results = []
    note = ''
    confirmDelete = false
  }

  // The form follows the active PBX picked in the header block.
  let shown = ''
  $effect(() => {
    const id = app.active
    if (id && id !== shown) {
      shown = id
      untrack(() => edit(id))
    }
  })

  async function save(): Promise<boolean> {
    doing = 'saving'
    try {
      const p = await ProfileService.Save($state.snapshot(form), $state.snapshot(secrets))
      await reload()
      edit(p.id)
      note = 'Perfil guardado.'
      notify('ok', `PBX guardada: ${p.name}.`)
      return true
    } catch (e) {
      note = errText(e)
      notify('fail', `No se pudo guardar: ${errText(e)}`, 10000)
      await reload()
      return false
    } finally {
      doing = ''
    }
  }

  async function runTest() {
    if (!form.id) return
    const id = form.id
    doing = 'testing'
    results = []
    try {
      const res = (await talk(ProfileService.Test(id))) ?? []
      if (form.id !== id) return // the sheet changed under the test: never stamp A's results on B
      results = res
      await tick()
      // Let the technician watch the stamps land without scrolling by hand.
      document.querySelector('.outcomes')?.scrollIntoView({ block: 'center' })
      const tried = res.filter((r) => !r.skipped)
      const ok = tried.filter((r) => r.ok).length
      if (tried.length === 0) notify('info', 'No hay canales habilitados para probar.')
      else if (ok === tried.length) notify('ok', `Prueba terminada: ${ok === 1 ? 'el canal conectó' : `los ${ok} canales conectaron`}.`)
      else notify('fail', `Prueba terminada: ${ok} de ${tried.length} canales conectaron. Vea el detalle en el paso 3.`, 10000)
    } catch (e) {
      note = errText(e)
      notify('fail', `No se pudo probar: ${errText(e)}`, 10000)
    } finally {
      doing = ''
    }
  }

  async function saveAndTest() {
    if (await save()) await runTest()
  }

  async function trust(r: ChannelResult) {
    doing = 'trusting'
    try {
      await ProfileService.TrustFingerprint(form.id, r.channel, r.fingerprint)
      await reload()
      edit(form.id)
      notify('ok', 'Huella guardada como confiable. Probando de nuevo…')
    } catch (e) {
      note = errText(e)
      notify('fail', `No se pudo guardar la huella: ${errText(e)}`, 10000)
      return
    } finally {
      doing = ''
    }
    await runTest()
  }

  async function remove() {
    if (!confirmDelete) {
      confirmDelete = true
      setTimeout(() => (confirmDelete = false), 4000)
      return
    }
    const name = form.name
    doing = 'deleting'
    try {
      await ProfileService.Delete(form.id)
      await reload()
      fresh()
      note = 'Perfil eliminado.'
      notify('ok', `PBX eliminada: ${name}.`)
    } catch (e) {
      note = errText(e)
      notify('fail', `No se pudo eliminar: ${errText(e)}`, 10000)
    } finally {
      doing = ''
    }
  }

  const resultFor = (ch: string) => results.find((r) => r.channel === ch)

  // ViciDial servers: same list-and-form pattern as the PBX profiles.
  let vform = $state<ViciProfile>(blankVici())
  let vsecrets = $state<ViciSecrets>(noViciSecrets())
  let vresults = $state<ChannelResult[]>([])
  let vnote = $state('')
  let vconfirmDelete = $state(false)
  let vdoing = $state<'' | 'saving' | 'testing' | 'trusting' | 'deleting'>('')
  const vidle = $derived(!vdoing && !app.busy)
  const vhas = $derived(app.vicis.find((v) => v.profile.id === vform.id)?.has)

  function vedit(id: string) {
    const v = app.vicis.find((v) => v.profile.id === id)
    if (!v) return
    vform = $state.snapshot(v.profile)
    vsecrets = noViciSecrets()
    vresults = []
    vnote = ''
    vconfirmDelete = false
  }

  function vfresh() {
    vform = blankVici()
    vsecrets = noViciSecrets()
    vresults = []
    vnote = ''
    vconfirmDelete = false
  }

  async function vsave(): Promise<boolean> {
    vdoing = 'saving'
    try {
      const v = await ProfileService.SaveVici($state.snapshot(vform), $state.snapshot(vsecrets))
      await reload()
      vedit(v.id)
      vnote = 'Servidor guardado.'
      notify('ok', `ViciDial guardado: ${v.name}.`)
      return true
    } catch (e) {
      vnote = errText(e)
      notify('fail', `No se pudo guardar: ${errText(e)}`, 10000)
      await reload()
      return false
    } finally {
      vdoing = ''
    }
  }

  async function vrunTest() {
    if (!vform.id) return
    const id = vform.id
    vdoing = 'testing'
    vresults = []
    try {
      const res = (await talk(ProfileService.TestVici(id))) ?? []
      if (vform.id !== id) return
      vresults = res
      await tick()
      document.querySelector('.vouts')?.scrollIntoView({ block: 'center' })
      const ok = res.filter((r) => r.ok).length
      if (ok === res.length) notify('ok', 'Prueba terminada: los 2 canales conectaron.')
      else notify('fail', `Prueba terminada: ${ok} de ${res.length} canales conectaron. Vea el detalle abajo.`, 10000)
    } catch (e) {
      vnote = errText(e)
      notify('fail', `No se pudo probar: ${errText(e)}`, 10000)
    } finally {
      vdoing = ''
    }
  }

  async function vsaveAndTest() {
    if (await vsave()) await vrunTest()
  }

  async function vtrust(r: ChannelResult) {
    vdoing = 'trusting'
    try {
      await ProfileService.TrustViciFingerprint(vform.id, r.fingerprint)
      await reload()
      vedit(vform.id)
      notify('ok', 'Huella guardada como confiable. Probando de nuevo…')
    } catch (e) {
      vnote = errText(e)
      notify('fail', `No se pudo guardar la huella: ${errText(e)}`, 10000)
      return
    } finally {
      vdoing = ''
    }
    await vrunTest()
  }

  async function vremove() {
    if (!vconfirmDelete) {
      vconfirmDelete = true
      setTimeout(() => (vconfirmDelete = false), 4000)
      return
    }
    const name = vform.name
    vdoing = 'deleting'
    try {
      await ProfileService.DeleteVici(vform.id)
      await reload()
      vfresh()
      vnote = 'Servidor eliminado.'
      notify('ok', `ViciDial eliminado: ${name}.`)
    } catch (e) {
      vnote = errText(e)
      notify('fail', `No se pudo eliminar: ${errText(e)}`, 10000)
    } finally {
      vdoing = ''
    }
  }
</script>

{#snippet outcome(ch: string, title: string, enabled: boolean, tilt: string, rs: ChannelResult[] = results, testing: boolean = doing === 'testing', onTrust: (r: ChannelResult) => void = trust)}
  {@const r = rs.find((x) => x.channel === ch)}
  <div class="outcome" class:fail={r && !r.ok && !r.skipped} aria-live="polite">
    <span class="out-name">{title}</span>
    {#if !enabled}
      <span class="pending">Deshabilitado</span>
    {:else if testing && !r}
      <span class="pending">Probando…</span>
    {:else if !r}
      <span class="pending">Sin probar</span>
    {:else if !r.skipped}
      <span class="stamp-row">
        <span class="stamp" class:bad={!r.ok} style:--r={tilt}>{r.ok ? 'Conectado' : 'Falló'}</span>
        <span class="ms">{r.millis} ms</span>
      </span>
      <span class="msg">{r.message}</span>
      {#if r.fingerprint}
        <code class="fp">{r.fingerprint}</code>
        <button type="button" class="btn small" onclick={() => onTrust(r)}>
          {r.fingerprintChanged ? 'Confiar en la nueva huella' : 'Confiar en esta huella'}
        </button>
      {/if}
    {/if}
  </div>
{/snippet}

<div class="page">
  <h1>Conexiones</h1>
  <p class="lead">Registre cada PBX y pruebe sus tres canales. Las contraseñas quedan cifradas en Windows.</p>

  {#if app.recovered}
    <p class="notice"><Icon name="alert" />
      <span>El archivo de perfiles estaba dañado. Se guardó una copia en <code>{app.recovered}</code> y se empezó en blanco.</span>
    </p>
  {/if}

  <section class="registry">
    <h2 class="reg-head">PBX registradas</h2>
    <ul class="ledger">
      {#each app.profiles as v (v.profile.id)}
        <li class:editing={v.profile.id === form.id}>
          <button class="name" onclick={() => edit(v.profile.id)} disabled={!idle}>{v.profile.name}</button>
          <code class="host">{v.profile.host}</code>
          {#if v.profile.id === app.active}
            <span class="active-pill"><Icon name="check" size={16} />Activa</span>
          {:else}
            <button class="btn small" onclick={() => switchPBX(v.profile.id)} disabled={!idle}>Usar</button>
          {/if}
        </li>
      {:else}
        <li class="empty">Sin perfiles todavía. Complete los pasos de abajo para registrar la primera PBX.</li>
      {/each}
    </ul>
  </section>

  <form id="perfil" class="steps" onsubmit={(e) => { e.preventDefault(); saveAndTest() }}>
    <section class="step">
      <h2 class="step-head"><span class="disc">1</span>{form.id ? 'Datos de la PBX' : 'Nueva PBX'}</h2>
      <div class="pair-wide">
        <label class="field">
          <span class="field-name">Nombre</span>
          <input class="control" bind:value={form.name} required placeholder="Hospital General" />
        </label>
        <label class="field">
          <span class="field-name">Host (nombre o IP)</span>
          <input class="control" bind:value={form.host} required placeholder="10.20.1.5" spellcheck="false" />
        </label>
        <label class="field">
          <span class="field-name">IP de voz (opcional)</span>
          <input class="control" bind:value={form.voiceIP} placeholder="la propone F-04" spellcheck="false" />
        </label>
      </div>
    </section>

    <section class="step">
      <h2 class="step-head"><span class="disc">2</span>Canales de acceso<span class="aside">Habilite los que use esta PBX</span></h2>
      <div class="chan-grid">
        <fieldset class="channel" class:off={!form.api.enabled}>
          <legend class="chan-head">
            <span>API (portal)</span>
            <label class="check"><input type="checkbox" bind:checked={form.api.enabled} /> Habilitado</label>
          </legend>
          <label class="field">
            <span class="field-name">URL base</span>
            <input class="control" bind:value={form.api.baseURL} placeholder={`http://${form.host || 'host'}`} disabled={!form.api.enabled} spellcheck="false" />
          </label>
          <label class="field">
            <span class="field-name">Usuario</span>
            <input class="control" bind:value={form.api.user} disabled={!form.api.enabled} />
          </label>
          <label class="field">
            <span class="field-name">Contraseña</span>
            <input class="control" type="password" bind:value={secrets.api} placeholder={has?.api ? 'guardada' : ''} disabled={!form.api.enabled} autocomplete="off" />
          </label>
          <p class="hint">El portal usa HTTP sin cifrar: la contraseña viaja en claro.</p>
        </fieldset>

        <fieldset class="channel" class:off={!form.ssh.enabled}>
          <legend class="chan-head">
            <span>SSH</span>
            <label class="check"><input type="checkbox" bind:checked={form.ssh.enabled} /> Habilitado</label>
          </legend>
          <div class="pair">
            <label class="field">
              <span class="field-name">Puerto</span>
              <input class="control" type="number" min="1" max="65535" bind:value={form.ssh.port} disabled={!form.ssh.enabled} />
            </label>
            <label class="field">
              <span class="field-name">Usuario</span>
              <input class="control" bind:value={form.ssh.user} disabled={!form.ssh.enabled} />
            </label>
          </div>
          <label class="field">
            <span class="field-name">Contraseña</span>
            <input class="control" type="password" bind:value={secrets.ssh} placeholder={has?.ssh ? 'guardada' : ''} disabled={!form.ssh.enabled} autocomplete="off" />
          </label>
          <label class="field">
            <span class="field-name">Llave privada (ruta, opcional)</span>
            <input class="control mono" bind:value={form.ssh.keyPath} placeholder="C:\Users\…\.ssh\id_ed25519" disabled={!form.ssh.enabled} spellcheck="false" />
          </label>
          <label class="field">
            <span class="field-name">Frase de la llave</span>
            <input class="control" type="password" bind:value={secrets.sshKey} placeholder={has?.sshKey ? 'guardada' : ''} disabled={!form.ssh.enabled} autocomplete="off" />
          </label>
        </fieldset>

        <fieldset class="channel" class:off={!form.ami.enabled}>
          <legend class="chan-head">
            <span>AMI</span>
            <label class="check"><input type="checkbox" bind:checked={form.ami.enabled} /> Habilitado</label>
          </legend>
          <div class="pair">
            <label class="field">
              <span class="field-name">Puerto</span>
              <input class="control" type="number" min="1" max="65535" bind:value={form.ami.port} disabled={!form.ami.enabled} />
            </label>
            <label class="field">
              <span class="field-name">Usuario</span>
              <input class="control" bind:value={form.ami.user} disabled={!form.ami.enabled} />
            </label>
          </div>
          <label class="field">
            <span class="field-name">Secreto</span>
            <input class="control" type="password" bind:value={secrets.ami} placeholder={has?.ami ? 'guardado' : ''} disabled={!form.ami.enabled} autocomplete="off" />
          </label>
          <p class="hint">AMI viaja sin cifrar: en la PBX limite el acceso (permit/deny) a la red de los técnicos.</p>
        </fieldset>
      </div>
    </section>

    <section class="step">
      <h2 class="step-head"><span class="disc">3</span>Prueba de conexión
        {#if doing === 'testing'}<span class="aside doing"><span class="spin"></span>Probando los canales…</span>{:else}<span class="aside">«Guardar y probar» la ejecuta</span>{/if}</h2>
      <!-- Three separate impressions, never one stamp pasted thrice. -->
      <div class="outcomes">
        {@render outcome('api', 'API', form.api.enabled, '-3deg')}
        {@render outcome('ssh', 'SSH', form.ssh.enabled, '-1.5deg')}
        {@render outcome('ami', 'AMI', form.ami.enabled, '-4.5deg')}
      </div>
    </section>
  </form>

  <div class="actions">
    <button class="btn primary" type="submit" form="perfil" disabled={!idle}>
      {#if doing === 'testing' || doing === 'trusting'}<span class="spin"></span>Probando…{:else if doing === 'saving'}<span class="spin"></span>Guardando…{:else}<span class="disc">3</span>Guardar y probar{/if}
    </button>
    <button class="btn" type="button" onclick={save} disabled={!idle}>Guardar</button>
    {#if form.id}
      <button class="btn" type="button" onclick={fresh} disabled={!idle}>Nueva PBX</button>
      <!-- Two-step: the second click of a double-click (detail 2) must never confirm. -->
      <button class="btn danger" type="button" onclick={(e) => e.detail <= 1 && remove()} disabled={!idle}>
        {#if doing === 'deleting'}<span class="spin"></span>Eliminando…{:else}{confirmDelete ? 'Confirmar: eliminar' : 'Eliminar'}{/if}
      </button>
    {/if}
    <span class="note" role="status">{note}</span>
  </div>

  <section class="registry vici">
    <h2 class="reg-head">Servidores ViciDial</h2>
    <ul class="ledger">
      {#each app.vicis as v (v.profile.id)}
        <li class:editing={v.profile.id === vform.id}>
          <button class="name" onclick={() => vedit(v.profile.id)} disabled={!vidle}>{v.profile.name}</button>
          <code class="host">{v.profile.host}</code>
        </li>
      {:else}
        <li class="empty">Sin servidores ViciDial todavía.</li>
      {/each}
    </ul>
  </section>

  <form id="vici" class="steps" onsubmit={(e) => { e.preventDefault(); vsaveAndTest() }}>
    <section class="step">
      <h2 class="step-head"><span class="disc">1</span>{vform.id ? 'Datos del ViciDial' : 'Nuevo ViciDial'}</h2>
      <div class="pair-wide">
        <label class="field">
          <span class="field-name">Nombre</span>
          <input class="control" bind:value={vform.name} required placeholder="ViciDial principal" />
        </label>
        <label class="field">
          <span class="field-name">Host (nombre o IP)</span>
          <input class="control" bind:value={vform.host} required placeholder="10.20.1.9" spellcheck="false" />
        </label>
        <label class="field">
          <span class="field-name">IP de voz (opcional)</span>
          <input class="control" bind:value={vform.voiceIP} placeholder="la propone F-04" spellcheck="false" />
        </label>
      </div>
    </section>

    <section class="step">
      <h2 class="step-head"><span class="disc">2</span>Canales de acceso</h2>
      <div class="chan-grid two">
        <fieldset class="channel">
          <legend class="chan-head"><span>Web (admin y API)</span></legend>
          <label class="field">
            <span class="field-name">URL web</span>
            <input class="control" bind:value={vform.web.baseURL} placeholder={`http://${vform.host || '<host>'}/vicidial`} spellcheck="false" />
          </label>
          <label class="field">
            <span class="field-name">Usuario web</span>
            <input class="control" bind:value={vform.web.user} />
          </label>
          <label class="field">
            <span class="field-name">Contraseña web</span>
            <input class="control" type="password" bind:value={vsecrets.web} placeholder={vhas?.web ? 'guardada' : ''} autocomplete="off" />
          </label>
          <p class="hint">La contraseña web viaja sin cifrar por la red local, igual que la del portal de la Xorcom.</p>
        </fieldset>

        <fieldset class="channel">
          <legend class="chan-head"><span>SSH (obligatorio)</span></legend>
          <div class="pair">
            <label class="field">
              <span class="field-name">Puerto</span>
              <input class="control" type="number" min="1" max="65535" bind:value={vform.ssh.port} />
            </label>
            <label class="field">
              <span class="field-name">Usuario</span>
              <input class="control" bind:value={vform.ssh.user} />
            </label>
          </div>
          <label class="field">
            <span class="field-name">Contraseña</span>
            <input class="control" type="password" bind:value={vsecrets.ssh} placeholder={vhas?.ssh ? 'guardada' : ''} autocomplete="off" />
          </label>
          <label class="field">
            <span class="field-name">Llave privada (ruta, opcional)</span>
            <input class="control mono" bind:value={vform.ssh.keyPath} placeholder="C:\Users\…\.ssh\id_ed25519" spellcheck="false" />
          </label>
          <label class="field">
            <span class="field-name">Frase de la llave</span>
            <input class="control" type="password" bind:value={vsecrets.sshKey} placeholder={vhas?.sshKey ? 'guardada' : ''} autocomplete="off" />
          </label>
        </fieldset>
      </div>
    </section>

    <section class="step">
      <h2 class="step-head"><span class="disc">3</span>Prueba de conexión
        {#if vdoing === 'testing'}<span class="aside doing"><span class="spin"></span>Probando los canales…</span>{:else}<span class="aside">«Guardar y probar» la ejecuta</span>{/if}</h2>
      <div class="outcomes vouts two">
        {@render outcome('web', 'Web', true, '-3deg', vresults, vdoing === 'testing', vtrust)}
        {@render outcome('ssh', 'SSH', true, '-1.5deg', vresults, vdoing === 'testing', vtrust)}
      </div>
    </section>
  </form>

  <div class="actions">
    <button class="btn primary" type="submit" form="vici" disabled={!vidle}>
      {#if vdoing === 'testing' || vdoing === 'trusting'}<span class="spin"></span>Probando…{:else if vdoing === 'saving'}<span class="spin"></span>Guardando…{:else}<span class="disc">3</span>Guardar y probar{/if}
    </button>
    <button class="btn" type="button" onclick={vsave} disabled={!vidle}>Guardar</button>
    {#if vform.id}
      <button class="btn" type="button" onclick={vfresh} disabled={!vidle}>Nuevo ViciDial</button>
      <button class="btn danger" type="button" onclick={(e) => e.detail <= 1 && vremove()} disabled={!vidle}>
        {#if vdoing === 'deleting'}<span class="spin"></span>Eliminando…{:else}{vconfirmDelete ? 'Confirmar: eliminar' : 'Eliminar'}{/if}
      </button>
    {/if}
    <span class="note" role="status">{vnote}</span>
  </div>
</div>

<style>
  .page { padding: 22px 28px 0; }
  .notice { margin-bottom: 18px; }

  /* The registry: every PBX on file, the active one marked. */
  .registry { margin-bottom: 18px; }
  .reg-head { margin-bottom: 8px; font: 800 16px/1.2 var(--f); }
  .ledger { margin: 0; padding: 0; list-style: none; border: 2px solid var(--rule); border-radius: 12px; background: var(--panel); overflow: hidden; }
  .ledger li { display: flex; align-items: center; gap: 16px; min-height: 52px; padding: 6px 12px 6px 16px; }
  .ledger li + li { border-top: 1px solid var(--rule); }
  .ledger li.editing { background: var(--tint); }
  .name {
    flex: 1; min-width: 0; padding: 0; border: 0; background: none; cursor: pointer; text-align: left;
    color: var(--sign); font: 700 16px/1.3 var(--f);
    text-decoration: underline; text-decoration-thickness: 1.5px; text-underline-offset: 3px;
  }
  .name:disabled { cursor: default; opacity: 0.6; }
  .host { width: 180px; color: var(--mute); font-size: 13px; }
  .active-pill { display: inline-flex; align-items: center; gap: 4px; height: 36px; padding: 0 12px; border-radius: 99px; background: var(--sign); color: var(--on-sign); font-weight: 700; font-size: 14px; }
  .empty { color: var(--mute); }

  .vici { margin-top: 28px; }
  .steps { display: grid; gap: 14px; }
  .pair-wide { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 14px; }

  /* Three channel columns split by 2px rules: one panel, no boxes inside it. */
  .chan-grid, .outcomes { display: grid; grid-template-columns: repeat(3, minmax(0, 1fr)); }
  .chan-grid.two, .outcomes.two { grid-template-columns: repeat(2, minmax(0, 1fr)); }
  .channel { display: grid; align-content: start; gap: 12px; min-width: 0; margin: 0; padding: 0 16px; border: 0; border-left: 2px solid var(--rule); }
  .channel:first-child, .outcome:first-child { padding-left: 0; border-left: 0; }
  .channel:last-child, .outcome:last-child { padding-right: 0; }
  .chan-head {
    display: flex; align-items: center; justify-content: space-between; gap: 8px;
    width: 100%; padding: 0 0 8px; border-bottom: 2px solid var(--rule);
    font: 800 15px/1.2 var(--f);
  }
  .chan-head .check { font-weight: 500; }
  .channel.off .chan-head > span { color: var(--mute); }
  .pair { display: grid; grid-template-columns: 92px minmax(0, 1fr); gap: 10px; }

  .outcome { display: grid; align-content: start; justify-items: start; gap: 10px; min-width: 0; min-height: 96px; padding: 2px 16px; border-left: 2px solid var(--rule); }
  .outcome.fail .out-name { color: var(--fail); }
  .out-name { font: 800 15px/1.2 var(--f); }
  .pending { color: var(--mute); font-size: 14px; }
  .stamp-row { display: flex; align-items: center; gap: 12px; }
  .msg { font-size: 14px; line-height: 1.4; }
  .outcome.fail .msg { color: var(--fail); }
  .ms { color: var(--mute); font-size: 13px; white-space: nowrap; }
  .fp { max-width: 100%; font-size: 13px; line-height: 1.45; word-break: break-all; }
</style>

