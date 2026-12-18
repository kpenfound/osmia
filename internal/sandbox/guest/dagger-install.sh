# The Claude kit writes settings as agent when creating a sandbox from this image.
install -d -o agent -g agent /home/agent/.claude
if ! command -v git >/dev/null; then
    apt-get update
    DEBIAN_FRONTEND=noninteractive apt-get install -y git
fi
installer=$(mktemp)
trap 'rm -f "$installer"' EXIT
curl -fsSL https://dl.dagger.io/dagger/install.sh -o "$installer"
sh "$installer"
