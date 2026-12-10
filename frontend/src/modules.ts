import type { Component } from 'svelte'
import Conexiones from './modules/Conexiones.svelte'
import Pines from './modules/Pines.svelte'
import Callback from './modules/Callback.svelte'
import ViciEnlace from './modules/ViciEnlace.svelte'
import ViciListas from './modules/ViciListas.svelte'

// Tool registry (frontend side): one line per tool, in directory order, each with its pictogram.
export const modules: { id: string; label: string; icon: string; component: Component }[] = [
  { id: 'conexiones', label: 'Conexiones', icon: 'plug', component: Conexiones },
  { id: 'pines', label: 'PINes masivos', icon: 'keypad', component: Pines },
  { id: 'callback', label: 'Devolución de llamada', icon: 'phone', component: Callback },
  { id: 'vicienlace', label: 'Enlace ViciDial', icon: 'link', component: ViciEnlace },
  { id: 'vicilistas', label: 'Listas ViciDial', icon: 'list', component: ViciListas },
]
