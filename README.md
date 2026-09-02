# repo-package

## Supported Repos

Currently this script supports Github

### Future features

- Codeberg
- Forgejo
- Gitea
- Gitlab

## Supported filetypes

- tarball
- zipfile
- executable
- appimage
- deb file
- rpm file
- pacman package file

## Other features

- Supports both local and installation over SSH (with --host)

## Configuration

An example software.conf (which goes in ~/.config/software.conf by default)
shows how the different settings can be used to try to find the right package
file instead the archives in the releases of the repo

