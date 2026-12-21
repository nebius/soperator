## How to install

```bash
cd ansible
python3 -m venv .venv
source .venv/bin/activate
pip install -r requirements.txt
pip install argcomplete
activate-global-python-argcomplete
source ~/.zshrc
```

## How to run

### Specify host
```bash
ansible-playbook -i inventory/jail/hosts.ini -l host -u root run.yml -D
```

### localhost
```bash
ansible-playbook -i inventory/jail/hosts.ini -l localhost run.yml -C -D
```

### Docker installation and upgrades

Fresh jail and login images use `docker_engine.yml`. For upgrades, `run.yml` and the legacy `docker_cli.yml` playbook run `docker_cli_migration` before `docker_engine`. The migration removes Ubuntu's `docker.io` and its conflicting Buildx and Compose plugins if `docker.io` is installed.

Use `-e docker_cli_migration_enabled=false` to skip the migration on a jail that already uses Docker CE.
