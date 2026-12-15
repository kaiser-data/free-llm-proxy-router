// Minimal i18n for the desktop UI. English is the default and the fallback.
// To add a language: add a dictionary below (any subset of keys is fine, missing
// keys fall back to English). It is picked up automatically by the detection
// and by the language switch in the top bar.
//
// Values may contain trusted static HTML ONLY for keys applied through
// data-i18n-html (never put user-provided text in these dictionaries).
const I18N = {
  en: {
    'brand.aria': 'Free LLM, home',
    'sidebar.workspace': 'YOUR WORKSPACE',
    'nav.overview': 'Overview',
    'nav.providers': 'Providers',
    'nav.connection': 'Connection',
    'sidebar.note': 'One key is enough to get started.<br /><b>More keys, more capacity.</b>',
    'sidebar.local': 'LOCAL & PRIVATE',
    'topbar.workspace': 'YOUR WORKSPACE',
    'topbar.overview': 'OVERVIEW',
    'topbar.local': 'ON THIS DEVICE',
    'lang.aria': 'Language',
    'hero.eyebrow': 'YOUR AI ROUTER, IN ONE PLACE',
    'hero.title': 'Hi! <span class="wave">✳</span><br />We take care of your <em>models.</em>',
    'hero.copy': 'Plug in your free providers. The router picks the right model and takes over when a service runs out.',
    'hero.caption': 'ONE ROUTER<br />MANY MODELS',
    'status.label': 'SERVICE STATUS',
    'status.ready': 'Ready when you are',
    'status.running': 'Your router is running!',
    'status.desc.nokey': 'Add an API key, then start your router.',
    'status.desc.keys': 'Your keys are ready. Start the router whenever you like.',
    'status.desc.running': 'Your tools can now connect.',
    'status.port': 'LOCAL PORT',
    'status.port.aria': 'Local port',
    'status.strategy': 'STRATEGY',
    'status.strategy.aria': 'Strategy',
    'status.start': 'Start the router',
    'status.stop': 'Stop the router',
    'providers.eyebrow': 'YOUR CONNECTIONS',
    'providers.title': 'Providers',
    'providers.subtitle': 'Add your API keys to enable your free models.',
    'providers.connected': 'connected',
    'providers.available': 'available',
    'providers.aria': 'Provider list',
    'provider.connected': 'CONNECTED',
    'provider.todo': 'TO SET UP',
    'provider.add': 'Add a key',
    'provider.change': 'Change key',
    'provider.groq.tagline': 'Lightning speed, fast answers',
    'provider.gemini.tagline': 'Strong models, no cost',
    'provider.openrouter.tagline': 'Lots of models, one key',
    'provider.huggingface.tagline': 'The open-source community',
    'provider.mistral.tagline': 'European open-weight AI',
    'provider.cerebras.tagline': 'Blazing-fast inference',
    'provider.github-models.tagline': 'Models, with your GitHub account',
    'provider.nvidia-nim.tagline': 'NVIDIA-optimized models',
    'connection.eyebrow': 'READY TO PLUG IN',
    'connection.title': 'One address.<br /><em>All your models.</em>',
    'connection.copy': 'Point your tools at your local router. Once it is started, they get access to all your connected providers.',
    'connection.docs': 'How to set it up',
    'connection.endpoint': 'YOUR ENDPOINT',
    'connection.compat': 'Compatible with OpenAI tools',
    'connection.copyBtn': 'Copy',
    'footer.note': 'BUILT TO RUN LOCALLY <b>·</b> YOUR KEYS STAY ON YOUR MACHINE',
    'footer.github': 'PROJECT ON GITHUB ↗',
    'modal.title': 'Connect {name}',
    'modal.subtitle': 'Your key stays on your computer. Promise.',
    'modal.label': 'API KEY',
    'modal.placeholder': 'Paste your key here',
    'modal.existing': '✓ A key is already saved. Enter a new key to replace it.',
    'modal.hint': 'No key yet?',
    'modal.getKey': 'Get one here ↗',
    'modal.cancel': 'Cancel',
    'modal.save': 'Save key',
    'modal.close': 'Close',
    'toast.saved': '{name} key saved on your computer.',
    'toast.saveFail': 'Could not save the key.',
    'toast.stopped': 'The router is stopped.',
    'toast.started': 'Off we go! Your router is online.',
    'toast.startFail': 'Oops, the router did not start.',
    'toast.copied': 'Address copied to the clipboard.',
    'toast.linkFail': 'Could not open this link.',
    'toast.statusFail': 'Could not read the router state.',
    'err.noTauri': 'Run the app with Tauri to use this feature.',
  },

  fr: {
    'brand.aria': 'Free LLM, accueil',
    'sidebar.workspace': 'TON ESPACE',
    'nav.overview': 'Vue d’ensemble',
    'nav.providers': 'Fournisseurs',
    'nav.connection': 'Connexion',
    'sidebar.note': 'Une clé suffit pour commencer.<br /><b>Plusieurs clés, plus de capacité.</b>',
    'sidebar.local': 'LOCAL & PRIVÉ',
    'topbar.workspace': 'TON ESPACE',
    'topbar.overview': 'VUE D’ENSEMBLE',
    'topbar.local': 'SUR CET APPAREIL',
    'lang.aria': 'Langue',
    'hero.eyebrow': 'TON ROUTEUR IA, EN UN SEUL ENDROIT',
    'hero.title': 'Salut! <span class="wave">✳</span><br />On s’occupe de tes <em>modèles.</em>',
    'hero.copy': 'Branche tes fournisseurs gratuits. Le routeur choisit le bon modèle et prend le relais si un service tombe à court.',
    'hero.caption': 'UN ROUTEUR<br />PLUSIEURS MODÈLES',
    'status.label': 'ÉTAT DU SERVICE',
    'status.ready': 'Prêt quand tu l’es',
    'status.running': 'Ton routeur roule!',
    'status.desc.nokey': 'Ajoute une clé API, puis démarre ton routeur.',
    'status.desc.keys': 'Tes clés sont prêtes. Démarre le routeur quand tu veux.',
    'status.desc.running': 'Tes outils peuvent maintenant se connecter.',
    'status.port': 'PORT LOCAL',
    'status.port.aria': 'Port local',
    'status.strategy': 'STRATÉGIE',
    'status.strategy.aria': 'Stratégie',
    'status.start': 'Démarrer le routeur',
    'status.stop': 'Arrêter le routeur',
    'providers.eyebrow': 'TES CONNEXIONS',
    'providers.title': 'Fournisseurs',
    'providers.subtitle': 'Ajoute tes clés API pour activer tes modèles gratuits.',
    'providers.connected': 'connectés',
    'providers.available': 'disponibles',
    'providers.aria': 'Liste des fournisseurs',
    'provider.connected': 'CONNECTÉ',
    'provider.todo': 'À CONFIGURER',
    'provider.add': 'Ajouter une clé',
    'provider.change': 'Changer la clé',
    'provider.groq.tagline': 'Vitesse éclair, réponses rapides',
    'provider.gemini.tagline': 'Des modèles solides, sans frais',
    'provider.openrouter.tagline': 'Plein de modèles, une seule clé',
    'provider.huggingface.tagline': 'La communauté open source',
    'provider.mistral.tagline': 'L’IA française, open source',
    'provider.cerebras.tagline': 'Inférence à toute vitesse',
    'provider.github-models.tagline': 'Des modèles, avec ton compte GitHub',
    'provider.nvidia-nim.tagline': 'Des modèles optimisés NVIDIA',
    'connection.eyebrow': 'PRÊT À BRANCHER',
    'connection.title': 'Une seule adresse.<br /><em>Tous tes modèles.</em>',
    'connection.copy': 'Configure tes outils pour qu’ils utilisent ton routeur local. Une fois démarré, ils auront accès à tous tes fournisseurs connectés.',
    'connection.docs': 'Comment le configurer',
    'connection.endpoint': 'TON POINT DE CONNEXION',
    'connection.compat': 'Compatible avec les outils OpenAI',
    'connection.copyBtn': 'Copier',
    'footer.note': 'FAIT POUR ROULER LOCALEMENT <b>·</b> TES CLÉS RESTENT SUR TON ORDI',
    'footer.github': 'PROJET SUR GITHUB ↗',
    'modal.title': 'Connecter {name}',
    'modal.subtitle': 'Ta clé reste sur ton ordi. Promis.',
    'modal.label': 'CLÉ API',
    'modal.placeholder': 'Colle ta clé ici',
    'modal.existing': '✓ Une clé est déjà enregistrée. Entre une nouvelle clé pour la remplacer.',
    'modal.hint': 'Pas encore de clé?',
    'modal.getKey': 'Va en chercher une ici ↗',
    'modal.cancel': 'Annuler',
    'modal.save': 'Enregistrer la clé',
    'modal.close': 'Fermer',
    'toast.saved': 'Clé {name} enregistrée sur ton ordi.',
    'toast.saveFail': 'Impossible d’enregistrer la clé.',
    'toast.stopped': 'Le routeur est arrêté.',
    'toast.started': 'C’est parti! Ton routeur est en ligne.',
    'toast.startFail': 'Oups, le routeur n’a pas démarré.',
    'toast.copied': 'Adresse copiée dans le presse-papiers.',
    'toast.linkFail': 'Impossible d’ouvrir ce lien.',
    'toast.statusFail': 'Impossible de lire l’état du routeur.',
    'err.noTauri': 'Lance l’application avec Tauri pour utiliser cette fonction.',
  },
};

// Backend (Rust) errors are English; these fragments are swapped for the active language.
const I18N_ERRORS = {
  fr: {
    'Could not find your home folder.': 'Impossible de trouver ton dossier personnel.',
    'Router state unavailable.': 'État du routeur indisponible.',
    'Could not check the router:': 'Impossible de vérifier le routeur :',
    'Unknown provider.': 'Ce fournisseur n’est pas reconnu.',
    'The API key cannot be empty.': 'La clé API ne peut pas être vide.',
    'Could not create the config folder:': 'Impossible de créer le dossier de config :',
    'Could not save the key:': 'Impossible d’enregistrer la clé :',
    'Could not protect the keys file:': 'Impossible de protéger le fichier des clés :',
    'Could not write the key:': 'Impossible d’écrire la clé :',
    'The configured binary does not exist:': 'Le binaire configuré n’existe pas :',
    'Could not locate the application:': 'Impossible de trouver l’application :',
    'free-llm-proxy binary not found.': 'Binaire free-llm-proxy introuvable.',
    'Choose a port between 1 and 65535.': 'Choisis un port entre 1 et 65535.',
    'Unknown strategy.': 'Cette stratégie n’est pas reconnue.',
    'The router is already running.': 'Le routeur roule déjà.',
    'Could not start the proxy': 'Impossible de démarrer le proxy',
    'Build it with make build-proxy.': 'Compile-le avec make build-proxy.',
    'Could not stop the router:': 'Impossible d’arrêter le routeur :',
    'Only HTTP and HTTPS links can be opened.': 'Seuls les liens Web HTTP et HTTPS peuvent être ouverts.',
    'Could not open the link:': 'Impossible d’ouvrir le lien :',
  },
};

const LANG_STORAGE_KEY = 'lang';
let currentLang = 'en';

// Saved choice > browser/OS language list > English.
function detectLang() {
  const saved = localStorage.getItem(LANG_STORAGE_KEY);
  if (saved && I18N[saved]) return saved;
  const preferred = navigator.languages?.length ? navigator.languages : [navigator.language];
  for (const tag of preferred) {
    const code = String(tag || '').toLowerCase().split('-')[0];
    if (I18N[code]) return code;
  }
  return 'en';
}

function t(key, vars = {}) {
  const template = I18N[currentLang]?.[key] ?? I18N.en[key] ?? key;
  return template.replace(/\{(\w+)\}/g, (_, name) => (name in vars ? vars[name] : `{${name}}`));
}

// Tauri rejects with a plain string; browsers throw Error objects.
function errorText(error, fallbackKey) {
  const raw = typeof error === 'string' ? error : error?.message;
  if (!raw) return t(fallbackKey);
  let message = raw;
  for (const [english, translated] of Object.entries(I18N_ERRORS[currentLang] || {})) {
    message = message.split(english).join(translated);
  }
  return message;
}

function applyI18n() {
  document.documentElement.lang = currentLang;
  document.querySelectorAll('[data-i18n]').forEach((el) => { el.textContent = t(el.dataset.i18n); });
  document.querySelectorAll('[data-i18n-html]').forEach((el) => { el.innerHTML = t(el.dataset.i18nHtml); });
  document.querySelectorAll('[data-i18n-aria]').forEach((el) => { el.setAttribute('aria-label', t(el.dataset.i18nAria)); });
  document.querySelectorAll('.lang-switch button').forEach((button) => {
    button.setAttribute('aria-pressed', String(button.dataset.lang === currentLang));
  });
}
