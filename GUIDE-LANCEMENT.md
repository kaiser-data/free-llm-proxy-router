# Lancer et mettre à jour Free LLM Router

Ce guide regroupe tout ce qu'il faut pour mettre le proxy en route sur cette machine,
puis l'utiliser depuis Cursor. Aucune clé API n'est écrite ici.

## 1. Prérequis

| Outil | Pourquoi | Vérifier |
|---|---|---|
| Go 1.23 ou plus récent (le projet compile avec 1.24) | compile le proxy | `go version` |
| Node.js | fait tourner pnpm | `node -v` |
| pnpm | lance les scripts `up` et `dev` | `pnpm -v` |
| Git 2.38 ou plus récent | vérifie et intègre les mises à jour | `git --version` |
| Make | lance la compilation Go | `make --version` |

## 2. Commandes du quotidien

Toutes les commandes se lancent à la racine du dépôt.

```bash
pnpm run up  # récupère les mises à jour, lance les tests et recompile les binaires
pnpm dev     # compile et démarre le proxy (127.0.0.1:8080 par défaut)
```

- Utilise `pnpm run up` pour mettre à jour le dépôt. La commande intégrée `pnpm up` met à jour les dépendances Node.
- `pnpm run up` récupère tous les dépôts distants et leurs tags. Il intègre la branche amont
  configurée pour la branche courante. Si Git détecte un conflit, la commande s'arrête avant
  la fusion. Ensuite, elle installe les dépendances du verrou pnpm, lance les tests Go et
  recompile les trois binaires (proxy, scan et bench).
- `pnpm dev` recompile le proxy depuis les sources à chaque lancement. Utilise Ctrl+C pour
  l'arrêter. Passe `pnpm dev --port 8081` pour changer de port.

### Application de bureau Tauri

Le tableau de bord permet de gérer les clés API, de choisir une stratégie et un port, et de
démarrer ou d'arrêter le proxy. L'interface suit la langue du système et propose un bouton EN / FR.

En plus des prérequis du proxy, il faut Rust 1.90 ou plus récent (via [rustup](https://rustup.rs))
et les [dépendances système de Tauri](https://v2.tauri.app/start/prerequisites/). Lance ces commandes
depuis la racine du dépôt.

```bash
pnpm install --frozen-lockfile
pnpm desktop:dev
pnpm desktop:build  # génère le paquet Debian
```

Les commandes `make desktop-dev` et `make desktop-build` restent disponibles. Le paquet Debian
inclut le binaire Go et le catalogue du checkout. L'application enregistre ses clés dans
`~/.free-llm-proxy-router/.env` (permissions `0600`).

## 3. Adresse à mettre dans Cursor

| Réglage | Valeur |
|---|---|
| Base URL (OpenAI-compatible) | `http://localhost:8080/v1` |
| Clé API | n'importe quelle valeur (ex. `unused`), ou ton `proxy.auth_token` s'il est défini |
| Nom du modèle | `auto` (ou une stratégie, ou un modèle gratuit listé par `GET /v1/models`) |

Dans Cursor : **Settings → Models → Override OpenAI Base URL**, colle l'adresse, puis ajoute
le modèle `auto`.

Pour le parcours Azure OpenAI de la branche Cursor, consulte la [section Cursor du README](README.md#cursor).
Ce parcours utilise le déploiement `jpcode` et une adresse HTTPS accessible à Cursor.

## 4. Vérifier que le proxy répond

Dans un second terminal :

```bash
curl -s http://127.0.0.1:8080/v1/models | head -c 300; echo
```

Une réponse JSON listant `auto` et des modèles signifie que tout est prêt.

Test d'une requête complète :

```bash
curl -s http://127.0.0.1:8080/v1/chat/completions \
  -H 'Content-Type: application/json' \
  -d '{"model":"auto","messages":[{"role":"user","content":"dis bonjour en un mot"}]}'
```

## 5. Configuration

Le proxy lit sa configuration dans cet ordre :

1. le fichier passé avec `-c chemin/vers/config.yaml`
2. `./config.yaml`
3. `~/.config/free-llm-proxy-router/config.yaml`
4. à défaut, `configs/config.example.yaml` (embarqué)

Créer ta propre config :

```bash
bash scripts/setup.sh    # écrit un config de départ dans ~/.config/free-llm-proxy-router/
```

Clés API : elles se mettent dans un fichier `.env` à la racine (ignoré par git), par exemple
`GROQ_API_KEY=...` et `OPENROUTER_API_KEY=...`. Les noms exacts sont dans
`configs/config.example.yaml`. Sans clé, le provider est ignoré au démarrage. Au démarrage,
le proxy affiche la liste des providers actifs et de ceux qui sont ignorés.

Réglages utiles dans la config :

- `proxy.host` : `127.0.0.1` par défaut. Ne mets `0.0.0.0` que si tu définis aussi
  `proxy.auth_token` (ou `PROXY_AUTH_TOKEN`). Sans token, le proxy refuse de démarrer sur une
  adresse non locale.
- `proxy.port` : `8080` par défaut.
- `proxy.auth_token` : si défini, les clients doivent l'envoyer comme clé API. Préfère la
  variable d'environnement `PROXY_AUTH_TOKEN` (dans `.env`) pour ne pas l'écrire dans un
  fichier.

## 6. Catalogue des modèles gratuits

Le proxy charge `configs/catalog.json`. S'il a plus de 24 h, il affiche un avertissement. Pour
le mettre à jour :

```bash
./bin/free-llm-scan update
```

## 7. Problèmes fréquents

| Symptôme | Cause probable | Solution |
|---|---|---|
| `./bin/free-llm-proxy: No such file or directory` | le binaire n'est pas compilé | `pnpm run up` (ou `make build-proxy`) |
| `pnpm up` ne fait pas de git pull | `up` est une commande intégrée de pnpm | utiliser `pnpm run up` |
| `pnpm run up` indique qu'il manque une branche amont | la branche ne suit aucune branche distante | `git branch --set-upstream-to=<remote>/<branche>` |
| `pnpm run up` signale un conflit | des changements locaux et distants touchent les mêmes fichiers | consulter `git status` et les chemins signalés par Git |
| `address already in use` sur 8080 | un autre proxy tourne déjà | Ctrl-C dans l'autre terminal, ou change `proxy.port` |
| `providers ready:` ne liste rien d'utile | pas de clé API | ajoute au moins une clé dans `.env` |
| Cursor ne se connecte pas | `localhost` non joignable depuis Cursor | voir section 3 (tunnel HTTPS) |
| `go: ... proxy.golang.org ... not allowed` | pas d'accès réseau au module proxy | relance avec accès à `proxy.golang.org` ou un cache Go local |
| Erreur `read-only file system` sur le cache Go | cache Go en lecture seule | `GOCACHE=$TMPDIR/go-build make build-proxy` |

## 8. Fichiers importants

- `package.json` : scripts `up` et `dev`
- `configs/config.example.yaml` : configuration de référence
- `configs/catalog.json` : catalogue des modèles gratuits
- `bin/` : binaires compilés (ignoré par git)
- `.env` : clés API (ignoré par git, ne jamais le committer)
