import { mount } from 'svelte';
import '../src/app.css';
import '../src/admin/admin.css';
import App from '../src/App.svelte';
import Admin from '../src/admin/Admin.svelte';

mount(App, { target: document.getElementById('app'), props: { Page: Admin, covers: true } });
