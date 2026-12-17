import { mount } from 'svelte';
import App from './App.svelte';
import OwnerDashboard from './OwnerDashboard.svelte';
import './app.css';

const target = document.getElementById('app');
const mode = import.meta.env.VITE_MANAGEMENT_MODE;
if (mode === 'owner-readonly') {
  mount(OwnerDashboard, { target });
} else if (!mode || mode === 'demo') {
  mount(App, { target });
} else {
  const message = document.createElement('p');
  message.setAttribute('role', 'alert');
  message.textContent = 'Mode dashboard tidak dikenali. Periksa VITE_MANAGEMENT_MODE.';
  target.replaceChildren(message);
}
