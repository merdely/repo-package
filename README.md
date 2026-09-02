# repo-package

## Supported Repos

Currently this script supports Github

### Planned Features

- Codeberg
- Forgejo
- Gitea
- Gitlab

## Supported Filetypes

- tarball
- zipfile
- executable
- appimage
- deb file
- rpm file
- pacman package file

## Other Features

- Supports both local and installation over SSH (with --host)

### Planned Features

- Support for using tokens with repos

## Configuration

An example software.conf (which goes in ~/.config/software.conf by default)
shows how the different settings can be used to try to find the right package
file instead the archives in the releases of the repo

