{
  perSystem =
    { pkgs, self', ... }:
    {
      devShells.default = pkgs.mkShell {
        inputsFrom = [ self'.packages.default ];

        packages = with pkgs; [
          gopls
          delve
          gnumake
          php
          phpPackages.composer
          git
          gh
        ];

        shellHook = ''
          export GOTOOLCHAIN=local
        '';
      };

      formatter = pkgs.nixfmt;
    };
}
